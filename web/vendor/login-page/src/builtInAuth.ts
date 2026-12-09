import {
  createAltchaPrefetcher,
  RETRYABLE_CHALLENGE_CODES,
} from "./altchaClient.ts";
import { ApiFailure } from "./apiError.ts";
import type { AuthAdapter, AuthResult } from "./types.ts";

async function call(fetchImpl: typeof fetch, url: string, body: unknown): Promise<Response> {
  return fetchImpl(url, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(body),
  });
}

function toFailure(res: Response, text: string, fallback: string): ApiFailure {
  let code = fallback;
  let retryAt: string | undefined;
  try {
    const parsed = JSON.parse(text) as { error?: string; retryAt?: string };
    if (parsed.error) code = parsed.error;
    if (typeof parsed.retryAt === "string") retryAt = parsed.retryAt;
  } catch {
    /* 非 JSON 体保底码 */
  }
  return new ApiFailure(text || res.statusText, res.status, code, retryAt);
}

export function createBuiltInAuth(fetchImpl: typeof fetch = fetch): AuthAdapter {
  const prefetcher = createAltchaPrefetcher(fetchImpl);

  async function postWithChallenge(
    url: string,
    payload: Record<string, unknown>,
    fallbackCode: string,
  ): Promise<{ res: Response; text: string }> {
    const attempt = async (forceFresh: boolean) => {
      const challenge = await prefetcher.consume(forceFresh);
      const body = challenge ? { ...payload, challenge } : payload;
      const res = await call(fetchImpl, url, body);
      const text = await res.text().catch(() => "");
      return { res, text, hadChallenge: Boolean(challenge) };
    };

    const first = await attempt(false);
    if (first.res.ok) return { res: first.res, text: first.text };
    const err = toFailure(first.res, first.text, fallbackCode);
    // Seamlessly refresh once when a prefetched proof expired or risk tier escalated.
    if (first.hadChallenge && RETRYABLE_CHALLENGE_CODES.has(err.code)) {
      const retry = await attempt(true);
      if (retry.res.ok) return { res: retry.res, text: retry.text };
      throw toFailure(retry.res, retry.text, fallbackCode);
    }
    throw err;
  }

  return {
    prefetchChallenge(): void {
      prefetcher.prefetch();
    },
    async startEmailCode(email: string): Promise<void> {
      await postWithChallenge("/api/auth/email/code/start", { email }, "unknown");
    },
    async verifyEmailCode(email: string, code: string): Promise<AuthResult> {
      const res = await call(fetchImpl, "/api/auth/email/code/verify", { email, code });
      const text = await res.text();
      if (!res.ok) throw toFailure(res, text, res.status === 401 ? "invalid_otp" : "unknown");
      return (text ? JSON.parse(text) : {}) as AuthResult;
    },
    async signIn(identifier: string, password: string): Promise<AuthResult> {
      const { text } = await postWithChallenge(
        "/api/auth/password",
        { email: identifier, password },
        "unknown",
      );
      return (text ? JSON.parse(text) : {}) as AuthResult;
    },
    async startPasswordResetCode(email: string): Promise<void> {
      await postWithChallenge(
        "/api/auth/email/code/start",
        { email, purpose: "password_reset" },
        "unknown",
      );
    },
    async confirmPasswordReset(email: string, code: string, password: string): Promise<void> {
      await postWithChallenge(
        "/api/auth/password/reset/confirm",
        { email, code, password },
        "unknown",
      );
    },
  };
}
