import { NextRequest, NextResponse } from "next/server";
import {
  callServer,
  setAuthCookies,
  toErrorResponse,
  UpstreamError,
} from "@/lib/server";
import {
  clientIPOf,
  opaqueSsoCode,
  pickSafeNextPath,
  safeIdentityReturnTarget,
} from "@/lib/sso";

export const dynamic = "force-dynamic";

// GET /api/auth/sso/landing — 门户一键登录着陆桥:
// 1) 缺 code 或格式非法直接返回 400(非 404);
// 2) 严格校验 next / return_to 为安全站内相对路径(防开放重定向,默认 /);
// 3) 经 Go /api/v1/auth/sso/exchange 换码后写入 HttpOnly SameSite=Lax pia_access / pia_refresh
//    并 303 重定向至安全相对目标(顶层 GET 导航兼容 SameSite=Lax,且不泄露 127.0.0.1 内部地址)。
export async function GET(req: NextRequest): Promise<NextResponse> {
  try {
    const params = req.nextUrl.searchParams;
    const codes = params.getAll("code");
    const code = codes.length === 1 ? opaqueSsoCode(codes[0]) : null;
    if (!code) {
      throw new UpstreamError(
        400,
        "invalid_request",
        "缺少有效的单点登录凭证(code)",
      );
    }
    const target = pickSafeNextPath(params, "/");
    const payload: Record<string, string> = { code };
    const returnTarget = safeIdentityReturnTarget(params.get("return_target"));
    if (returnTarget) {
      payload.return_target = returnTarget;
    }
    const data = await callServer("/api/v1/auth/sso/exchange", {
      method: "POST",
      body: payload,
      clientIP: clientIPOf(req),
    });
    const pair = data as unknown as {
      access_token?: string;
      refresh_token?: string;
    };
    if (!pair?.access_token || !pair?.refresh_token) {
      throw new UpstreamError(
        502,
        "upstream_rejected",
        "单点登录换码返回不完整",
      );
    }
    const res = new NextResponse(null, {
      status: 303,
      headers: {
        Location: target,
        "Cache-Control": "no-store",
        "Referrer-Policy": "no-referrer",
        "X-Content-Type-Options": "nosniff",
      },
    });
    setAuthCookies(res, pair.access_token, pair.refresh_token);
    return res;
  } catch (e) {
    const res = toErrorResponse(e);
    res.headers.set("Cache-Control", "no-store");
    res.headers.set("Referrer-Policy", "no-referrer");
    return res;
  }
}
