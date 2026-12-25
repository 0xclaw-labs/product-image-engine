import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { NextRequest } from "next/server";

import { POST as exchangePOST } from "@/app/api/auth/sso/exchange/route";
import { GET as landingGET } from "@/app/api/auth/sso/landing/route";
import { POST as logoutPOST } from "@/app/api/auth/logout/route";
import { GET as sessionGET } from "@/app/api/auth/session/route";
import { opaqueSsoCode, pickSafeNextPath, safeNextPath } from "@/lib/sso";

function makeReq(
  url: string,
  init: NonNullable<ConstructorParameters<typeof NextRequest>[1]> = {},
): NextRequest {
  return new NextRequest(`https://product-image.modelxing.com${url}`, init);
}

const origSecure = process.env.PRODUCT_COOKIE_SECURE;

beforeEach(() => {
  vi.restoreAllMocks();
  delete process.env.PRODUCT_COOKIE_SECURE;
});

afterEach(() => {
  vi.unstubAllGlobals();
  if (origSecure === undefined) delete process.env.PRODUCT_COOKIE_SECURE;
  else process.env.PRODUCT_COOKIE_SECURE = origSecure;
});

describe("SSO 站内安全路径与 code 校验", () => {
  it("允许安全站内相对路径并保留合法深链参数", () => {
    expect(safeNextPath("/")).toBe("/");
    expect(safeNextPath("/start")).toBe("/start");
    expect(safeNextPath("/projects/prj_1")).toBe("/projects/prj_1");
    expect(safeNextPath("/start?project=prj_1#top")).toBe("/start?project=prj_1#top");
  });

  it("拦截开放重定向、协议相对路径、反斜杠、编码斜杠、控制字符与 /api 自环", () => {
    for (const bad of [
      "",
      "   ",
      "https://evil.example/steal",
      "http://evil.example/",
      "//evil.example/path",
      "/\\evil.example",
      "\\\\evil.example",
      "javascript:alert(1)",
      "/%2f%2fevil.example",
      "/%5cevil.example",
      "/a/..//evil.example",
      "/%2e%2e//evil.example",
      "/.///evil.example",
      "/%09//evil.example",
      "/%0d%0aSet-Cookie:x=1",
      "/start\r\nSet-Cookie: x=1",
      "/api",
      "/api/auth/logout",
      "/api/auth/sso/landing?code=x",
      "/projects/../api/auth/logout",
      "relative/no-slash",
    ]) {
      expect(safeNextPath(bad), bad).toBe("/");
    }
  });

  it("pickSafeNextPath 优先 next，其次 return_to，缺省回 /", () => {
    expect(pickSafeNextPath(new URLSearchParams("next=/projects&return_to=/start"))).toBe("/projects");
    expect(pickSafeNextPath(new URLSearchParams("return_to=/start?project=p1"))).toBe("/start?project=p1");
    expect(pickSafeNextPath(new URLSearchParams("next=https://evil.example&return_to=/projects"))).toBe("/");
    expect(pickSafeNextPath(new URLSearchParams("next=/projects&next=https://evil.example"))).toBe("/");
    expect(pickSafeNextPath(new URLSearchParams("return_to=/start&return_to=https://evil.example"))).toBe("/");
    expect(pickSafeNextPath(new URLSearchParams(""))).toBe("/");
  });

  it("opaqueSsoCode 拒绝空值、超长与非法字符", () => {
    expect(opaqueSsoCode("abc-123_456.789~0")).toBe("abc-123_456.789~0");
    expect(opaqueSsoCode("")).toBeNull();
    expect(opaqueSsoCode("   ")).toBeNull();
    expect(opaqueSsoCode("has space")).toBeNull();
    expect(opaqueSsoCode("<script>")).toBeNull();
    expect(opaqueSsoCode("a".repeat(513))).toBeNull();
  });
});

describe("POST /api/auth/sso/exchange", () => {
  it("缺 code 或非法 JSON 返回 400 且不触达 Go 服务", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);

    const r1 = await exchangePOST(
      makeReq("/api/auth/sso/exchange", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({}),
      }),
    );
    expect(r1.status).toBe(400);
    expect((await r1.json()).error?.code).toBe("invalid_request");

    const r2 = await exchangePOST(
      makeReq("/api/auth/sso/exchange", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: "not-json",
      }),
    );
    expect(r2.status).toBe(400);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("换码成功:携带内部凭据头调 Go，写入 HttpOnly Lax pia_access/pia_refresh 并尊重 PRODUCT_COOKIE_SECURE", async () => {
    process.env.PRODUCT_COOKIE_SECURE = "1";
    let seenUrl = "";
    let seenHeaders: Record<string, string> = {};
    let seenBody = "";
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        seenUrl = url;
        seenHeaders = Object.fromEntries(new Headers(init?.headers).entries());
        seenBody = String(init?.body ?? "");
        return new Response(
          JSON.stringify({
            access_token: "sso-acc-1",
            refresh_token: "sso-ref-1",
            token_type: "Bearer",
            expires_in: 1800,
            principal: { user_id: "usr_sso", account_id: "acct_sso", tenant_id: "acct_sso" },
          }),
          { status: 200 },
        );
      }),
    );

    const res = await exchangePOST(
      makeReq("/api/auth/sso/exchange", {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-forwarded-for": "203.0.113.10, 10.0.0.1",
        },
        body: JSON.stringify({ code: "code-ok-1", return_target: "ti-product-image-web" }),
      }),
    );

    expect(res.status).toBe(200);
    expect(seenUrl).toBe("http://127.0.0.1:18220/api/v1/auth/sso/exchange");
    expect(seenHeaders["x-product-internal-token"]).toBe("test-internal-token");
    expect(seenHeaders["x-forwarded-for"]).toBe("203.0.113.10");
    expect(JSON.parse(seenBody)).toEqual({
      code: "code-ok-1",
      return_target: "ti-product-image-web",
    });
    expect(res.headers.get("cache-control")).toBe("no-store");

    const setCookies = res.headers.getSetCookie();
    expect(setCookies.some((c) => c.startsWith("pia_access=sso-acc-1;") && c.includes("HttpOnly") && /SameSite=lax/i.test(c) && c.includes("Secure"))).toBe(true);
    expect(setCookies.some((c) => c.startsWith("pia_refresh=sso-ref-1;") && c.includes("HttpOnly") && /SameSite=lax/i.test(c) && c.includes("Secure"))).toBe(true);
    expect(await res.json()).toEqual({
      principal: { user_id: "usr_sso", account_id: "acct_sso", tenant_id: "acct_sso" },
    });
  });

  it("PRODUCT_COOKIE_SECURE 未开启时不带 Secure 属性", async () => {
    process.env.PRODUCT_COOKIE_SECURE = "0";
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(
          JSON.stringify({
            access_token: "sso-acc-2",
            refresh_token: "sso-ref-2",
            principal: { user_id: "usr_2" },
          }),
          { status: 200 },
        ),
      ),
    );
    const res = await exchangePOST(
      makeReq("/api/auth/sso/exchange", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ code: "code-ok-2" }),
      }),
    );
    expect(res.status).toBe(200);
    const setCookies = res.headers.getSetCookie();
    expect(setCookies.length).toBe(2);
    for (const c of setCookies) {
      expect(c).not.toContain("Secure");
    }
  });

  it("上游拒绝(401/403)或不可达(503)透传状态码且不写 Cookie", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(
          JSON.stringify({ error: { code: "sso_code_replayed", message: "凭证已被使用" } }),
          { status: 401 },
        ),
      ),
    );
    const res = await exchangePOST(
      makeReq("/api/auth/sso/exchange", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ code: "replayed" }),
      }),
    );
    expect(res.status).toBe(401);
    expect(res.headers.getSetCookie()).toEqual([]);
    expect((await res.json()).error?.code).toBe("sso_code_replayed");
  });
});

describe("GET /api/auth/sso/landing", () => {
  it("缺 code 或非法 code 返回 400(非 404)且不触达上游", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);

    const r1 = await landingGET(makeReq("/api/auth/sso/landing"));
    expect(r1.status).toBe(400);
    expect((await r1.json()).error?.code).toBe("invalid_request");

    const r2 = await landingGET(makeReq("/api/auth/sso/landing?code=%20%20"));
    expect(r2.status).toBe(400);

    const r3 = await landingGET(makeReq("/api/auth/sso/landing?code=bad%20code"));
    expect(r3.status).toBe(400);

    // HPP 重复 code 参数 → 400
    const r4 = await landingGET(makeReq("/api/auth/sso/landing?code=a&code=b"));
    expect(r4.status).toBe(400);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("换码成功:写 HttpOnly SameSite=Lax pia_access/pia_refresh 并 303 重定向至默认 /", async () => {
    process.env.PRODUCT_COOKIE_SECURE = "1";
    let seenInternalToken = "";
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) => {
        seenInternalToken = new Headers(init?.headers).get("x-product-internal-token") ?? "";
        return new Response(
          JSON.stringify({
            access_token: "land-acc-1",
            refresh_token: "land-ref-1",
            principal: { user_id: "usr_1", account_id: "acct_1" },
          }),
          { status: 200 },
        );
      }),
    );

    const res = await landingGET(makeReq("/api/auth/sso/landing?code=valid-land-1"));
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe("/");
    expect(res.headers.get("cache-control")).toBe("no-store");
    expect(res.headers.get("referrer-policy")).toBe("no-referrer");
    expect(seenInternalToken).toBe("test-internal-token");

    const setCookies = res.headers.getSetCookie();
    expect(setCookies.some((c) => c.startsWith("pia_access=land-acc-1;") && c.includes("HttpOnly") && /SameSite=lax/i.test(c) && c.includes("Secure"))).toBe(true);
    expect(setCookies.some((c) => c.startsWith("pia_refresh=land-ref-1;") && c.includes("HttpOnly") && /SameSite=lax/i.test(c) && c.includes("Secure"))).toBe(true);
  });

  it("支持安全站内 next / return_to,并拦截开放重定向回落 /", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(
          JSON.stringify({ access_token: "a", refresh_token: "r", principal: { user_id: "u" } }),
          { status: 200 },
        ),
      ),
    );

    const rNext = await landingGET(makeReq("/api/auth/sso/landing?code=c1&next=%2Fprojects%2Fp1"));
    expect(rNext.status).toBe(303);
    expect(rNext.headers.get("location")).toBe("/projects/p1");

    const rReturnTo = await landingGET(makeReq("/api/auth/sso/landing?code=c2&return_to=%2Fstart%3Fproject%3Dp2"));
    expect(rReturnTo.status).toBe(303);
    expect(rReturnTo.headers.get("location")).toBe("/start?project=p2");

    for (const evil of [
      "https%3A%2F%2Fevil.example%2Fpwn",
      "%2F%2Fevil.example",
      "%2F%5Cevil.example",
      "%2Fapi%2Fauth%2Flogout",
    ]) {
      const rEvil = await landingGET(makeReq(`/api/auth/sso/landing?code=c3&next=${evil}`));
      expect(rEvil.status).toBe(303);
      expect(rEvil.headers.get("location")).toBe("/");
    }
  });

  it("上游换码失败时透传错误状态且不设 Cookie", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(
          JSON.stringify({ error: { code: "sso_code_invalid", message: "凭证无效" } }),
          { status: 401 },
        ),
      ),
    );
    const res = await landingGET(makeReq("/api/auth/sso/landing?code=expired-1"));
    expect(res.status).toBe(401);
    expect(res.headers.get("location")).toBeNull();
    expect(res.headers.getSetCookie()).toEqual([]);
  });

  it("登出清理 pia_access/pia_refresh 后会话立即失效(不回弹重登)", async () => {
    process.env.PRODUCT_COOKIE_SECURE = "1";
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(null, { status: 204 })),
    );
    const outRes = await logoutPOST(
      makeReq("/api/auth/logout", {
        method: "POST",
        headers: {
          "content-type": "application/json",
          cookie: "pia_access=land-acc-1; pia_refresh=land-ref-1",
        },
        body: "{}",
      }),
    );
    expect(outRes.status).toBe(204);
    const cleared = outRes.headers.getSetCookie();
    expect(cleared.some((c) => c.startsWith("pia_access=;") && c.includes("Max-Age=0") && c.includes("Secure"))).toBe(true);
    expect(cleared.some((c) => c.startsWith("pia_refresh=;") && c.includes("Max-Age=0") && c.includes("Secure"))).toBe(true);

    // 清空 cookie 后直接探 session → 401,不会触发任何 SSO 回弹
    const sessFetch = vi.fn();
    vi.stubGlobal("fetch", sessFetch);
    const sessRes = await sessionGET(makeReq("/api/auth/session"));
    expect(sessRes.status).toBe(401);
    expect(sessFetch).not.toHaveBeenCalled();
  });
});
