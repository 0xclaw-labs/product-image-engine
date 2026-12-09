import test from "node:test";
import assert from "node:assert/strict";
import { createBuiltInAuth } from "../src/builtInAuth.ts";
import { ApiFailure } from "../src/apiError.ts";

function fetchMock(routes: Record<string, { status: number; body?: string }>, calls: { url: string; init?: RequestInit }[]) {
  return (async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    const hit = Object.entries(routes).find(([pattern]) => url.includes(pattern));
    if (!hit) throw new Error("unexpected url " + url);
    return new Response(hit[1].body ?? null, { status: hit[1].status });
  }) as typeof fetch;
}

test("start 发 POST /api/auth/email/code/start 且 body 含 email", async () => {
  const calls: { url: string; init?: RequestInit }[] = [];
  const auth = createBuiltInAuth(fetchMock({ "/code/start": { status: 200 } }, calls));
  await auth.startEmailCode("a@b.c");
  const postCalls = calls.filter((c) => c.init?.method === "POST");
  assert.equal(calls[0].url, "/api/auth/challenge");
  assert.equal(postCalls[0].url, "/api/auth/email/code/start");
  assert.equal(postCalls[0].init?.method, "POST");
  assert.equal(String(postCalls[0].init?.body), JSON.stringify({ email: "a@b.c" }));
});

test("verify 2xx 返回解析后的 JSON 会话数据", async () => {
  const auth = createBuiltInAuth(fetchMock({ "/code/verify": { status: 200, body: '{"token":"t1"}' } }, []));
  const result = await auth.verifyEmailCode("a@b.c", "123456");
  assert.deepEqual(result, { token: "t1" });
});

test("verify 401 归一为 invalid_otp 的 ApiFailure", async () => {
  const auth = createBuiltInAuth(fetchMock({ "/code/verify": { status: 401, body: "unauthorized" } }, []));
  await assert.rejects(auth.verifyEmailCode("a@b.c", "000000"), (e: ApiFailure) => e.code === "invalid_otp" && e.status === 401);
});

test("password 失败透传响应体 error 字段为 code", async () => {
  const auth = createBuiltInAuth(fetchMock({ "/auth/password": { status: 403, body: '{"error":"invalid_credentials"}' } }, []));
  await assert.rejects(auth.signIn("u", "p"), (e: ApiFailure) => e.code === "invalid_credentials");
});

test("startPasswordResetCode 发 purpose=password_reset，confirmPasswordReset 发 reset/confirm", async () => {
  const calls: { url: string; init?: RequestInit }[] = [];
  const auth = createBuiltInAuth(
    fetchMock(
      {
        "/code/start": { status: 202, body: '{"ok":true}' },
        "/password/reset/confirm": { status: 200, body: '{"ok":true}' },
      },
      calls,
    ),
  );
  await auth.startPasswordResetCode!("a@b.c");
  await auth.confirmPasswordReset!("a@b.c", "654321", "NewPass2026!");
  const postCalls = calls.filter((c) => c.init?.method === "POST");
  assert.equal(postCalls[0].url, "/api/auth/email/code/start");
  assert.equal(String(postCalls[0].init?.body), JSON.stringify({ email: "a@b.c", purpose: "password_reset" }));
  assert.equal(postCalls[1].url, "/api/auth/password/reset/confirm");
  assert.equal(
    String(postCalls[1].init?.body),
    JSON.stringify({ email: "a@b.c", code: "654321", password: "NewPass2026!" }),
  );
});
