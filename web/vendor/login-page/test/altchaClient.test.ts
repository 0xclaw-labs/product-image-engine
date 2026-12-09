import assert from "node:assert/strict";
import crypto from "node:crypto";
import test from "node:test";
import v8 from "node:v8";
import vm from "node:vm";

import { createBuiltInAuth } from "../src/builtInAuth.ts";
import { createAltchaPrefetcher, solveAltchaChallenge } from "../src/altchaClient.ts";

function makeChallenge(secretNum: number, maxnumber = 500, tier = 0) {
  const salt = `aabbccddeeff001122334455?expires=${Math.floor(Date.now() / 1000) + 180}&tier=${tier}`;
  const challenge = crypto.createHash("sha256").update(salt + String(secretNum)).digest("hex");
  const signature = crypto.createHmac("sha256", "test-key").update(challenge).digest("hex");
  return {
    algorithm: "SHA-256",
    challenge,
    maxnumber,
    salt,
    signature,
    tier,
    expiresAt: new Date(Date.now() + 180_000).toISOString(),
  };
}

test("solveAltchaChallenge solves SHA-256 preimage and encodes valid base64 JSON payload", async () => {
  const ch = makeChallenge(137, 500, 0);
  const solved = await solveAltchaChallenge(ch);
  const decoded = JSON.parse(Buffer.from(solved.payload, "base64").toString("utf8")) as {
    algorithm: string;
    challenge: string;
    number: number;
    salt: string;
    signature: string;
  };
  assert.equal(decoded.algorithm, "SHA-256");
  assert.equal(decoded.challenge, ch.challenge);
  assert.equal(decoded.number, 137);
  assert.equal(decoded.salt, ch.salt);
  assert.equal(decoded.signature, ch.signature);
});

test("createAltchaPrefetcher caches on prefetch and consumes once", async () => {
  let calls = 0;
  const fakeFetch: typeof fetch = async () => {
    calls++;
    return new Response(JSON.stringify(makeChallenge(42 + calls, 200, 0)), {
      status: 200,
      headers: { "content-type": "application/json" },
    });
  };
  const prefetcher = createAltchaPrefetcher(fakeFetch);
  prefetcher.prefetch();
  // Consume reuses the prefetched challenge without issuing a second GET.
  const first = await prefetcher.consume();
  assert.ok(first);
  assert.equal(calls, 1);

  // Second consume must fetch a fresh challenge (never replays spent proof).
  const second = await prefetcher.consume();
  assert.ok(second);
  assert.notEqual(first, second);
  assert.equal(calls, 2);
});

test("createBuiltInAuth attaches solved challenge and silently retries once on challenge_upgrade_required", async () => {
  let challengeGets = 0;
  let startPosts = 0;
  const fakeFetch: typeof fetch = async (input, init) => {
    const url = String(input);
    if (url === "/api/auth/challenge") {
      challengeGets++;
      const tier = challengeGets === 1 ? 0 : 2;
      return new Response(JSON.stringify(makeChallenge(19, 100, tier)), {
        status: 200,
        headers: { "content-type": "application/json" },
      });
    }
    if (url === "/api/auth/email/code/start") {
      startPosts++;
      const body = JSON.parse(String(init?.body ?? "{}")) as { email?: string; challenge?: string };
      assert.equal(body.email, "user@example.com");
      assert.ok(body.challenge, "challenge must be attached");
      if (startPosts === 1) {
        return new Response(JSON.stringify({ error: "challenge_upgrade_required" }), {
          status: 400,
          headers: { "content-type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ ok: true }), {
        status: 202,
        headers: { "content-type": "application/json" },
      });
    }
    return new Response("not found", { status: 404 });
  };

  const auth = createBuiltInAuth(fakeFetch);
  await auth.startEmailCode("user@example.com");
  assert.equal(challengeGets, 2);
  assert.equal(startPosts, 2);
});

test("createAltchaPrefetcher aborts cleanly when response body stalls", async () => {
  const stalledFetch: typeof fetch = async () =>
    ({
      ok: true,
      status: 200,
      json: () => new Promise(() => {}), // never resolves
    }) as unknown as Response;

  const prefetcher = createAltchaPrefetcher(stalledFetch, "/api/auth/challenge", {
    fetchTimeoutMs: 40,
    solveTimeoutMs: 100,
  });
  const t0 = Date.now();
  const proof = await prefetcher.consume();
  assert.equal(proof, undefined);
  assert.ok(Date.now() - t0 < 500, "stalled body must abort within fetchTimeoutMs");
});

test("solveAltchaChallenge enforces total solve deadline across fallback loop", async () => {
  const impossible = makeChallenge(999_999, 5_000_000, 2);
  const t0 = Date.now();
  await assert.rejects(
    solveAltchaChallenge(impossible, { timeoutMs: 25 }),
    /timed out/i,
  );
  assert.ok(Date.now() - t0 < 500, "solver must honor total timeoutMs deadline");
});

test("solveAltchaChallenge aborts at hard deadline even when crypto.subtle.digest stalls forever", async () => {
  const subtle = globalThis.crypto?.subtle;
  assert.ok(subtle, "WebCrypto subtle must exist in Node test runtime");
  const origDigest = subtle.digest.bind(subtle);
  // Monkey-patch subtle.digest to hang indefinitely (never resolves).
  Object.defineProperty(subtle, "digest", {
    configurable: true,
    writable: true,
    value: () => new Promise<ArrayBuffer>(() => {}),
  });
  try {
    const ch = makeChallenge(5, 50, 0);
    const t0 = Date.now();
    await assert.rejects(
      solveAltchaChallenge(ch, { timeoutMs: 35 }),
      /timed out/i,
    );
    assert.ok(Date.now() - t0 < 400, "stalled subtle.digest must abort at hard deadline");
  } finally {
    Object.defineProperty(subtle, "digest", {
      configurable: true,
      writable: true,
      value: origDigest,
    });
  }
});

test("solveAltchaChallenge keeps O(1) Promise.race & heap overhead vs legacy per-iteration negative control", async () => {
  v8.setFlagsFromString("--expose_gc");
  const gc = vm.runInNewContext("gc") as () => void;
  const iterations = 40_000;

  // 1. Negative control: reproduce the old buggy per-iteration Promise.race pattern
  //    against a still-pending deadline promise and prove it retains > 8 MiB even after GC.
  let resolveLegacyDeadline!: () => void;
  const legacyDeadline = new Promise<void>((r) => {
    resolveLegacyDeadline = r;
  });
  gc();
  const legacyBefore = process.memoryUsage().heapUsed;
  for (let n = 0; n < iterations; n++) {
    await Promise.race([Promise.resolve(n), legacyDeadline]);
  }
  gc();
  const legacyDeltaMiB = (process.memoryUsage().heapUsed - legacyBefore) / (1024 * 1024);
  resolveLegacyDeadline();
  assert.ok(
    legacyDeltaMiB > 8,
    `negative control must reproduce O(N) reaction retention (>8 MiB), got ${legacyDeltaMiB.toFixed(2)} MiB`,
  );

  // 2. Fixed solver: spy on Promise.race (must be O(1) <= 1 call across 40,000 iterations)
  //    AND measure post-GC heap delta (must stay < 3 MiB, >4x below negative control).
  const origRace = Promise.race;
  let raceCalls = 0;
  Promise.race = ((values: Iterable<unknown>) => {
    raceCalls++;
    return origRace.call(Promise, Array.from(values));
  }) as typeof Promise.race;

  let solvedPayload = "";
  let fixedDeltaMiB = 0;
  try {
    const ch = makeChallenge(iterations, iterations + 5_000, 1);
    gc();
    const fixedBefore = process.memoryUsage().heapUsed;
    const solved = await solveAltchaChallenge(ch, { timeoutMs: 15_000 });
    solvedPayload = solved.payload;
    gc();
    fixedDeltaMiB = (process.memoryUsage().heapUsed - fixedBefore) / (1024 * 1024);
  } finally {
    Promise.race = origRace;
  }

  const decoded = JSON.parse(Buffer.from(solvedPayload, "base64").toString("utf8")) as { number: number };
  assert.equal(decoded.number, iterations);
  assert.ok(raceCalls <= 1, `fallback solve must call Promise.race at most once (O(1)), got ${raceCalls}`);
  console.log(
    `[altcha-heap-40k] legacy_neg_ctrl=${legacyDeltaMiB.toFixed(2)}MiB fixed_solver=${fixedDeltaMiB.toFixed(2)}MiB race_calls=${raceCalls}`,
  );
  assert.ok(
    fixedDeltaMiB < 3 && fixedDeltaMiB < legacyDeltaMiB / 4,
    `fixed solver heap delta (${fixedDeltaMiB.toFixed(2)} MiB) must stay < 3 MiB and <1/4 of legacy (${legacyDeltaMiB.toFixed(2)} MiB)`,
  );
});
