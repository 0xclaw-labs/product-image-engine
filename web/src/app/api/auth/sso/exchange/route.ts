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
  safeIdentityReturnTarget,
} from "@/lib/sso";

export const dynamic = "force-dynamic";

// POST /api/auth/sso/exchange — 用统一门户签发的一次性 code 经 Go 后端换取会话并写入
// HttpOnly Lax pia_access / pia_refresh Cookie(尊重 PRODUCT_COOKIE_SECURE)。
export async function POST(req: NextRequest): Promise<NextResponse> {
  try {
    const body = (await req.json().catch(() => null)) as {
      code?: unknown;
      return_target?: unknown;
    } | null;
    const code = opaqueSsoCode(body?.code);
    if (!code) {
      throw new UpstreamError(
        400,
        "invalid_request",
        "缺少有效的单点登录凭证(code)",
      );
    }
    const payload: Record<string, string> = { code };
    const returnTarget = safeIdentityReturnTarget(body?.return_target);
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
      principal?: unknown;
    };
    if (!pair?.access_token || !pair?.refresh_token) {
      throw new UpstreamError(
        502,
        "upstream_rejected",
        "单点登录换码返回不完整",
      );
    }
    const res = NextResponse.json({ principal: pair.principal });
    res.headers.set("Cache-Control", "no-store");
    setAuthCookies(res, pair.access_token, pair.refresh_token);
    return res;
  } catch (e) {
    const res = toErrorResponse(e);
    res.headers.set("Cache-Control", "no-store");
    return res;
  }
}
