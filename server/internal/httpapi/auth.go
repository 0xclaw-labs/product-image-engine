package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/bianjiefilm/product-image-engine/server/internal/platform"
)

// 认证端点:登录/刷新/登出/会话。全部走 platform-identity 标准内部端点;
// 本产品不保存口令、不派生身份,只持有换来的令牌并本地校验。

type authPairResponse struct {
	AccessToken  string             `json:"access_token"`
	RefreshToken string             `json:"refresh_token"`
	TokenType    string             `json:"token_type"`
	ExpiresIn    int64              `json:"expires_in"`
	Principal    platform.Principal `json:"principal"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "请求体必须是 JSON")
		return
	}
	req.Email = strings.TrimSpace(req.Email)
	if req.Email == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "邮箱与口令不能为空")
		return
	}
	pair, err := s.Ident.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		if errors.Is(err, platform.ErrUnavailable) {
			s.mapPlatformErr(w, "平台身份", err)
			return
		}
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "登录失败:邮箱或口令不正确,或账号不存在")
		return
	}
	p, verr := s.Verify.Verify(r.Context(), pair.AccessToken)
	if verr != nil {
		s.writeAuthError(w, verr)
		return
	}
	writeJSON(w, http.StatusOK, authPairResponse{
		AccessToken: pair.AccessToken, RefreshToken: pair.RefreshToken,
		TokenType: pair.TokenType, ExpiresIn: pair.ExpiresIn, Principal: p,
	})
}

// handleSSOExchange 用统一门户签发的一次性 SSO code 换取本产品会话令牌,
// 经本地 JWKS 校验 aud/签名后返回与 handleLogin 同形的 authPairResponse。
func (s *Server) handleSSOExchange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code         string `json:"code"`
		ReturnTarget string `json:"return_target"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "请求体必须是 JSON")
		return
	}
	req.Code = strings.TrimSpace(req.Code)
	if !validOpaqueSSOCode(req.Code) {
		writeErr(w, http.StatusBadRequest, "invalid_request", "缺少有效的单点登录凭证(code)")
		return
	}
	clientIP := requestClientIP(r)
	pair, err := s.Ident.ExchangeSSO(r.Context(), req.Code, strings.TrimSpace(req.ReturnTarget), clientIP)
	if err != nil {
		s.writeSSOExchangeError(w, err)
		return
	}
	p, verr := s.Verify.Verify(r.Context(), pair.AccessToken)
	if verr != nil {
		s.writeAuthError(w, verr)
		return
	}
	writeJSON(w, http.StatusOK, authPairResponse{
		AccessToken: pair.AccessToken, RefreshToken: pair.RefreshToken,
		TokenType: pair.TokenType, ExpiresIn: pair.ExpiresIn, Principal: p,
	})
}

func (s *Server) writeSSOExchangeError(w http.ResponseWriter, err error) {
	if isUnavailable(err) {
		s.mapPlatformErr(w, "平台身份", err)
		return
	}
	var idErr *platform.IdentityHTTPError
	if !errors.As(err, &idErr) {
		writeErr(w, http.StatusBadGateway, "upstream_rejected", "平台身份服务拒绝了单点登录换码请求")
		return
	}
	switch idErr.Status {
	case http.StatusTooManyRequests:
		writeErr(w, http.StatusTooManyRequests, "rate_limited", "单点登录尝试过于频繁，请稍后重试")
	case http.StatusForbidden:
		switch idErr.Code {
		case "membership_required":
			writeErr(w, http.StatusForbidden, "membership_required", "当前账号尚未开通产品图工作台使用权限")
		case "user_disabled":
			writeErr(w, http.StatusForbidden, "user_disabled", "当前账号已被停用，请联系管理员")
		default:
			code := idErr.Code
			if code == "" {
				code = "forbidden"
			}
			writeErr(w, http.StatusForbidden, code, "单点登录被拒绝，当前账号无访问权限")
		}
	case http.StatusUnauthorized:
		switch idErr.Code {
		case "sso_code_replayed":
			writeErr(w, http.StatusUnauthorized, "sso_code_replayed", "单点登录凭证已被使用，请从门户重新进入")
		case "sso_audience_mismatch":
			writeErr(w, http.StatusUnauthorized, "sso_audience_mismatch", "单点登录凭证与当前应用不匹配，请从门户重新进入")
		case "sso_return_target_mismatch":
			writeErr(w, http.StatusUnauthorized, "sso_return_target_mismatch", "单点登录回跳目标不匹配，请从门户重新进入")
		default:
			code := idErr.Code
			if code == "" {
				code = "sso_code_invalid"
			}
			writeErr(w, http.StatusUnauthorized, code, "单点登录凭证无效或已过期，请从门户重新进入")
		}
	case http.StatusBadRequest:
		code := idErr.Code
		if code == "" {
			code = "invalid_request"
		}
		writeErr(w, http.StatusBadRequest, code, "单点登录请求参数无效")
	default:
		code := idErr.Code
		if code == "" {
			code = "upstream_rejected"
		}
		writeErr(w, http.StatusBadGateway, code, "平台身份服务拒绝了单点登录换码请求")
	}
}

func validOpaqueSSOCode(code string) bool {
	if len(code) == 0 || len(code) > 512 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '~' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func requestClientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	return strings.TrimSpace(r.Header.Get("X-Real-Ip"))
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.RefreshToken) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "缺少 refresh_token")
		return
	}
	pair, err := s.Ident.Refresh(r.Context(), req.RefreshToken)
	if err != nil {
		if isUnavailable(err) {
			s.mapPlatformErr(w, "平台身份", err)
			return
		}
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "刷新失败:会话可能已过期,请重新登录")
		return
	}
	p, verr := s.Verify.Verify(r.Context(), pair.AccessToken)
	if verr != nil {
		s.writeAuthError(w, verr)
		return
	}
	writeJSON(w, http.StatusOK, authPairResponse{
		AccessToken: pair.AccessToken, RefreshToken: pair.RefreshToken,
		TokenType: pair.TokenType, ExpiresIn: pair.ExpiresIn, Principal: p,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFrom(r.Context())
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)
	if err := s.Ident.Logout(r.Context(), req.RefreshToken, p.UserID); err != nil {
		if isUnavailable(err) {
			s.mapPlatformErr(w, "平台身份", err)
			return
		}
		writeErr(w, http.StatusBadGateway, "upstream_rejected", "平台身份服务拒绝了登出请求")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFrom(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"principal": p})
}

func isUnavailable(err error) bool { return errors.Is(err, platform.ErrUnavailable) }
