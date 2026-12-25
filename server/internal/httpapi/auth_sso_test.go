package httpapi

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bianjiefilm/product-image-engine/server/internal/config"
	"github.com/bianjiefilm/product-image-engine/server/internal/platform"
)

func ssoErrCode(m map[string]any) string {
	if e, ok := m["error"].(map[string]any); ok {
		code, _ := e["code"].(string)
		return code
	}
	return ""
}

func newSSOIdentityStub(t *testing.T, handler func(st *idStub, w http.ResponseWriter, r *http.Request)) *idStub {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	st := &idStub{priv: priv, kid: "sso-kid-1"}
	st.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/jwks.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
				"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA", "kid": st.kid,
				"x": base64.RawURLEncoding.EncodeToString(pub),
			}}})
			return
		}
		handler(st, w, r)
	}))
	t.Cleanup(st.srv.Close)
	return st
}

func newSSOFixture(t *testing.T, st *idStub) *fixture {
	t.Helper()
	f := newFixture(t, func(c *config.Config) {
		c.IdentityBaseURL = st.srv.URL
		c.IdentityAppHost = "product-image.modelxing.com"
		c.IdentitySSOReturnTarget = "ti-product-image-web"
	})
	f.srv.Ident = &platform.IdentityClient{
		BaseURL:         st.srv.URL,
		AppID:           "product-image",
		Token:           "id-tok",
		AppHost:         "product-image.modelxing.com",
		SSOReturnTarget: "ti-product-image-web",
	}
	f.srv.Verify = platform.NewVerifier(st.srv.URL, "product-image", "")
	f.rearm(t)
	return f
}

func TestSSOExchangeValidationAndInternalAuth(t *testing.T) {
	var upstreamCalls atomic.Int32
	st := newSSOIdentityStub(t, func(_ *idStub, w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	f := newSSOFixture(t, st)

	// 缺少内部凭据 → 401
	req, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/api/v1/auth/sso/exchange", strings.NewReader(`{"code":"abc"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("缺内部凭据应 401, got %d", res.StatusCode)
	}

	// 非法 JSON → 400
	reqBad, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/api/v1/auth/sso/exchange", strings.NewReader(`not-json`))
	reqBad.Header.Set("X-Product-Internal-Token", "it-test")
	reqBad.Header.Set("Content-Type", "application/json")
	resBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatal(err)
	}
	resBad.Body.Close()
	if resBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400, got %d", resBad.StatusCode)
	}

	// 缺 code / 空 code / 非法字符 code → 400 且不触达上游
	for _, body := range []map[string]any{
		{},
		{"code": ""},
		{"code": "   "},
		{"code": "bad code with space"},
		{"code": "bad\ncode"},
	} {
		status, m := f.do(t, http.MethodPost, "/api/v1/auth/sso/exchange", "", body)
		if status != http.StatusBadRequest || ssoErrCode(m) != "invalid_request" {
			t.Fatalf("body=%v 应 400 invalid_request, got %d %v", body, status, m)
		}
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("参数无效不应调用上游, calls=%d", upstreamCalls.Load())
	}
}

func TestSSOExchangeSuccessAndSessionUsable(t *testing.T) {
	var seenHost, seenXFH, seenXFF, seenRT string
	st := newSSOIdentityStub(t, func(stub *idStub, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/sso/exchange" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		seenHost = r.Host
		seenXFH = r.Header.Get("X-Forwarded-Host")
		seenXFF = r.Header.Get("X-Forwarded-For")
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var req struct {
			Code         string `json:"code"`
			ReturnTarget string `json:"return_target"`
			Target       string `json:"target"`
		}
		if err := dec.Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_json"}`))
			return
		}
		seenRT = req.ReturnTarget
		if req.Code != "valid-sso-code-1" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"sso_code_invalid"}`))
			return
		}
		tok := stub.mint("sso-user@modelxing.com", "product-image")
		w.Header().Add("Set-Cookie", "product-image_refresh=; Path=/api/auth; Max-Age=0")
		w.Header().Add("Set-Cookie", "product-image_access="+tok+"; Path=/; Max-Age=1800; HttpOnly; SameSite=Lax; Domain=.modelxing.com")
		w.Header().Add("Set-Cookie", "product-image_refresh=rt-sso-real-1; Path=/api/auth; Max-Age=2592000; HttpOnly; SameSite=Lax; Domain=.modelxing.com")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":          true,
			"accessToken": tok,
			"expiresIn":   1800,
		})
	})
	f := newSSOFixture(t, st)

	req, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/api/v1/auth/sso/exchange", strings.NewReader(`{"code":"valid-sso-code-1"}`))
	req.Header.Set("X-Product-Internal-Token", "it-test")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", "198.51.100.42")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("换码成功应 200, got %d", res.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)
	principal, _ := body["principal"].(map[string]any)
	if access == "" || refresh != "rt-sso-real-1" || body["token_type"] != "Bearer" {
		t.Fatalf("响应令牌字段异常: %v", body)
	}
	if principal["user_id"] == "" || principal["account_id"] == "" {
		t.Fatalf("principal 不完整: %v", principal)
	}
	if seenHost != "product-image.modelxing.com" || seenXFH != "product-image.modelxing.com" || seenXFF != "198.51.100.42" {
		t.Fatalf("上游请求头异常: host=%q xfh=%q xff=%q", seenHost, seenXFH, seenXFF)
	}
	if seenRT != "ti-product-image-web" {
		t.Fatalf("默认 return_target 异常: %q", seenRT)
	}

	// 换出的 access_token 可直接通过 /api/v1/auth/session 与业务端点校验
	stSess, sess := f.do(t, http.MethodGet, "/api/v1/auth/session", access, nil)
	if stSess != http.StatusOK {
		t.Fatalf("换码后 session 应 200, got %d %v", stSess, sess)
	}
	stProj, _ := f.do(t, http.MethodGet, "/api/v1/projects", access, nil)
	if stProj != http.StatusOK {
		t.Fatalf("换码后 projects 应 200, got %d", stProj)
	}
}

func TestSSOExchangeUpstreamErrorsAndAudienceDefense(t *testing.T) {
	cases := []struct {
		name           string
		upstreamStatus int
		upstreamBody   string
		wantStatus     int
		wantCode       string
	}{
		{"code_invalid", 401, `{"error":"sso_code_invalid"}`, 401, "sso_code_invalid"},
		{"code_replayed", 401, `{"error":"sso_code_replayed"}`, 401, "sso_code_replayed"},
		{"audience_mismatch", 401, `{"error":"sso_audience_mismatch"}`, 401, "sso_audience_mismatch"},
		{"target_mismatch", 401, `{"error":"sso_return_target_mismatch"}`, 401, "sso_return_target_mismatch"},
		{"membership_required", 403, `{"error":"membership_required"}`, 403, "membership_required"},
		{"user_disabled", 403, `{"error":"user_disabled"}`, 403, "user_disabled"},
		{"rate_limited", 429, `{"error":"rate_limited"}`, 429, "rate_limited"},
		{"bad_request", 400, `{"error":"invalid_json"}`, 400, "invalid_json"},
		{"app_not_found", 404, `{"error":"app_not_found"}`, 502, "app_not_found"},
		{"upstream_503", 503, `{"error":"identity_unavailable"}`, 503, "upstream_unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newSSOIdentityStub(t, func(_ *idStub, w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.upstreamStatus)
				_, _ = w.Write([]byte(tc.upstreamBody))
			})
			f := newSSOFixture(t, st)
			status, m := f.do(t, http.MethodPost, "/api/v1/auth/sso/exchange", "", map[string]string{"code": "code-x"})
			if status != tc.wantStatus || ssoErrCode(m) != tc.wantCode {
				t.Fatalf("got %d %q (%v), want %d %q", status, ssoErrCode(m), m, tc.wantStatus, tc.wantCode)
			}
		})
	}

	t.Run("wrong_aud_jwt_rejected_locally", func(t *testing.T) {
		st := newSSOIdentityStub(t, func(stub *idStub, w http.ResponseWriter, _ *http.Request) {
			badTok := stub.mint("user@modelxing.com", "other-app")
			w.Header().Add("Set-Cookie", "product-image_refresh=rt-1; Path=/api/auth; Max-Age=3600")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "accessToken": badTok, "expiresIn": 600})
		})
		f := newSSOFixture(t, st)
		status, m := f.do(t, http.MethodPost, "/api/v1/auth/sso/exchange", "", map[string]string{"code": "code-bad-aud"})
		if status != http.StatusUnauthorized || ssoErrCode(m) != "unauthenticated" {
			t.Fatalf("错误 aud 令牌应本地拒收 401, got %d %v", status, m)
		}
	})

	t.Run("identity_unreachable_is_503", func(t *testing.T) {
		f := newFixture(t, func(c *config.Config) { c.IdentityBaseURL = "http://127.0.0.1:1" })
		status, m := f.do(t, http.MethodPost, "/api/v1/auth/sso/exchange", "", map[string]string{"code": "code-dead"})
		if status != http.StatusServiceUnavailable || ssoErrCode(m) != "upstream_unavailable" {
			t.Fatalf("身份不可达应 503 upstream_unavailable, got %d %v", status, m)
		}
	})
}
