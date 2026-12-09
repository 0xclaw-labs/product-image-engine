/**
 * Headless ALTCHA v1 proof-of-work client (zero external dependencies).
 *
 * Design principles:
 * - Zero visible CAPTCHA box / zero "I am human" checkbox / zero layout shift.
 * - Prefetch on email input focus so solving completes in the background while
 *   the user types (0ms perceived wait on submit).
 * - Uses an inline Blob Web Worker with WebCrypto SHA-256 when available so
 *   the main UI thread stays 60fps; falls back to chunked WebCrypto or pure-JS
 *   SHA-256 in non-HTTPS local LAN or test environments.
 */

export interface AltchaChallengeResponse {
  algorithm: string;
  challenge: string;
  maxnumber: number;
  salt: string;
  signature: string;
  tier?: number;
  expiresAt?: string;
}

export interface AltchaSolvedProof {
  payload: string; // base64-encoded JSON AltchaPayload
  expiresAtMs: number;
  tier: number;
}

// Minimal pure-JS SHA-256 fallback for insecure contexts (e.g. LAN HTTP dev)
// where crypto.subtle is unavailable.
const K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

function sha256HexSync(asciiOrUtf8: string): string {
  const bytes = new TextEncoder().encode(asciiOrUtf8);
  const bitLen = bytes.length * 8;
  const paddedLen = Math.ceil((bytes.length + 9) / 64) * 64;
  const buf = new Uint8Array(paddedLen);
  buf.set(bytes);
  buf[bytes.length] = 0x80;
  const view = new DataView(buf.buffer);
  view.setUint32(paddedLen - 8, Math.floor(bitLen / 0x100000000), false);
  view.setUint32(paddedLen - 4, bitLen >>> 0, false);

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;
  const w = new Uint32Array(64);

  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(offset + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const s0 = ((w[i - 15] >>> 7) | (w[i - 15] << 25)) ^ ((w[i - 15] >>> 18) | (w[i - 15] << 14)) ^ (w[i - 15] >>> 3);
      const s1 = ((w[i - 2] >>> 17) | (w[i - 2] << 15)) ^ ((w[i - 2] >>> 19) | (w[i - 2] << 13)) ^ (w[i - 2] >>> 10);
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    let a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7;
    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
      const ch = (e & f) ^ (~e & g);
      const temp1 = (h + S1 + ch + K[i] + w[i]) >>> 0;
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const temp2 = (S0 + maj) >>> 0;
      h = g; g = f; f = e; e = (d + temp1) >>> 0;
      d = c; c = b; b = a; a = (temp1 + temp2) >>> 0;
    }
    h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0; h5 = (h5 + f) >>> 0; h6 = (h6 + g) >>> 0; h7 = (h7 + h) >>> 0;
  }
  return [h0, h1, h2, h3, h4, h5, h6, h7].map((n) => n.toString(16).padStart(8, "0")).join("");
}

const B64_CHARS = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

function encodeBase64(text: string): string {
  if (typeof btoa === "function") {
    return btoa(text);
  }
  const bytes = new TextEncoder().encode(text);
  let out = "";
  for (let i = 0; i < bytes.length; i += 3) {
    const a = bytes[i];
    const b = i + 1 < bytes.length ? bytes[i + 1] : 0;
    const c = i + 2 < bytes.length ? bytes[i + 2] : 0;
    const triple = (a << 16) | (b << 8) | c;
    out += B64_CHARS[(triple >> 18) & 63];
    out += B64_CHARS[(triple >> 12) & 63];
    out += i + 1 < bytes.length ? B64_CHARS[(triple >> 6) & 63] : "=";
    out += i + 2 < bytes.length ? B64_CHARS[triple & 63] : "=";
  }
  return out;
}

function bytesToHex(bytes: Uint8Array): string {
  let out = "";
  for (let i = 0; i < bytes.length; i++) {
    out += bytes[i].toString(16).padStart(2, "0");
  }
  return out;
}

const WORKER_SCRIPT = `
self.onmessage = async function(ev) {
  const { salt, challenge, maxnumber } = ev.data;
  const enc = new TextEncoder();
  const subtle = self.crypto && self.crypto.subtle;
  if (!subtle) {
    self.postMessage({ number: -1, fallback: true });
    return;
  }
  for (let n = 0; n <= maxnumber; n++) {
    const buf = await subtle.digest("SHA-256", enc.encode(salt + n));
    const arr = new Uint8Array(buf);
    let hex = "";
    for (let i = 0; i < arr.length; i++) hex += arr[i].toString(16).padStart(2, "0");
    if (hex === challenge) {
      self.postMessage({ number: n });
      return;
    }
  }
  self.postMessage({ number: -1 });
};
`;

const DEFAULT_SOLVE_TIMEOUT_MS = 15_000;
const DEFAULT_FETCH_TIMEOUT_MS = 8_000;

interface WorkerSolveResult {
  kind: "solved" | "not_found" | "fallback" | "timeout";
  number?: number;
}

async function solveWithWorker(
  ch: AltchaChallengeResponse,
  timeoutMs: number,
): Promise<WorkerSolveResult> {
  if (timeoutMs <= 0) {
    return { kind: "timeout" };
  }
  if (
    typeof Worker === "undefined" ||
    typeof Blob === "undefined" ||
    typeof URL === "undefined" ||
    typeof URL.createObjectURL !== "function"
  ) {
    return { kind: "fallback" };
  }
  let url = "";
  let worker: Worker | null = null;
  let timer: ReturnType<typeof setTimeout> | null = null;
  try {
    url = URL.createObjectURL(new Blob([WORKER_SCRIPT], { type: "application/javascript" }));
    worker = new Worker(url);
    return await new Promise<WorkerSolveResult>((resolve) => {
      if (!worker) return resolve({ kind: "fallback" });
      let settled = false;
      const finish = (val: WorkerSolveResult) => {
        if (settled) return;
        settled = true;
        if (timer) clearTimeout(timer);
        resolve(val);
      };
      timer = setTimeout(() => finish({ kind: "timeout" }), timeoutMs);
      worker.onmessage = (ev: MessageEvent<{ number: number; fallback?: boolean }>) => {
        if (ev.data?.fallback) {
          finish({ kind: "fallback" });
        } else if (typeof ev.data?.number === "number" && ev.data.number >= 0) {
          finish({ kind: "solved", number: ev.data.number });
        } else {
          finish({ kind: "not_found" });
        }
      };
      worker.onerror = () => finish({ kind: "fallback" });
      worker.postMessage({ salt: ch.salt, challenge: ch.challenge, maxnumber: ch.maxnumber });
    });
  } catch {
    return { kind: "fallback" };
  } finally {
    if (timer) clearTimeout(timer);
    worker?.terminate();
    if (url) URL.revokeObjectURL(url);
  }
}

export async function solveAltchaChallenge(
  ch: AltchaChallengeResponse,
  options?: { timeoutMs?: number },
): Promise<AltchaSolvedProof> {
  if (ch.algorithm !== "SHA-256") {
    throw new Error(`unsupported challenge algorithm: ${ch.algorithm}`);
  }
  const timeoutMs = options?.timeoutMs ?? DEFAULT_SOLVE_TIMEOUT_MS;
  const deadlineMs = Date.now() + timeoutMs;

  let found = -1;
  const workerRes = await solveWithWorker(ch, Math.max(0, deadlineMs - Date.now()));
  if (workerRes.kind === "timeout") {
    throw new Error("altcha solve timed out");
  }
  if (workerRes.kind === "solved" && typeof workerRes.number === "number") {
    found = workerRes.number;
  } else if (workerRes.kind === "fallback") {
    const remaining = deadlineMs - Date.now();
    if (remaining <= 0) {
      throw new Error("altcha solve timed out");
    }
    const subtle = typeof globalThis !== "undefined" ? globalThis.crypto?.subtle : undefined;
    const enc = new TextEncoder();
    const DEADLINE = Symbol("altcha_deadline");
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const deadlinePromise = new Promise<typeof DEADLINE>((resolve) => {
      timer = setTimeout(() => {
        cancelled = true;
        resolve(DEADLINE);
      }, remaining);
    });
    // Race the entire fallback loop ONCE against deadlinePromise (O(1) reaction
    // memory even at maxnumber=400,000, while still aborting immediately if
    // crypto.subtle.digest() hangs indefinitely).
    const runFallbackLoop = async (): Promise<number> => {
      if (subtle) {
        for (let n = 0; n <= ch.maxnumber; n++) {
          if (cancelled || ((n & 255) === 0 && Date.now() >= deadlineMs)) {
            return -2;
          }
          const digest = await subtle.digest("SHA-256", enc.encode(ch.salt + n));
          if (cancelled) {
            return -2;
          }
          if (bytesToHex(new Uint8Array(digest)) === ch.challenge) {
            return n;
          }
        }
      } else {
        // Chunked sync fallback so UI never freezes even on non-HTTPS LAN devices.
        for (let n = 0; n <= ch.maxnumber; n++) {
          if (cancelled || ((n & 255) === 0 && Date.now() >= deadlineMs)) {
            return -2;
          }
          if (sha256HexSync(ch.salt + n) === ch.challenge) {
            return n;
          }
          if ((n & 1023) === 1023) {
            await new Promise<void>((r) => setTimeout(r, 0));
          }
        }
      }
      return -1;
    };
    try {
      const raced = await Promise.race([runFallbackLoop(), deadlinePromise]);
      if (raced === DEADLINE || raced === -2) {
        cancelled = true;
        throw new Error("altcha solve timed out");
      }
      found = raced;
    } finally {
      cancelled = true;
      if (timer !== undefined) clearTimeout(timer);
    }
  }
  if (found < 0) {
    throw new Error("failed to solve altcha challenge");
  }
  const payload = encodeBase64(
    JSON.stringify({
      algorithm: ch.algorithm,
      challenge: ch.challenge,
      number: found,
      salt: ch.salt,
      signature: ch.signature,
    }),
  );
  const parsedExp = ch.expiresAt ? Date.parse(ch.expiresAt) : NaN;
  const expiresAtMs = Number.isFinite(parsedExp) ? parsedExp : Date.now() + 150_000;
  return {
    payload,
    expiresAtMs,
    tier: typeof ch.tier === "number" ? ch.tier : 0,
  };
}

export interface AltchaPrefetcher {
  prefetch(): void;
  consume(forceFresh?: boolean): Promise<string | undefined>;
  invalidate(): void;
}

const EXPIRY_SAFETY_MARGIN_MS = 25_000;

export function createAltchaPrefetcher(
  fetchImpl: typeof fetch = fetch,
  endpoint = "/api/auth/challenge",
  options?: { fetchTimeoutMs?: number; solveTimeoutMs?: number },
): AltchaPrefetcher {
  let cached: AltchaSolvedProof | null = null;
  let inflight: Promise<AltchaSolvedProof | null> | null = null;
  const fetchTimeoutMs = options?.fetchTimeoutMs ?? DEFAULT_FETCH_TIMEOUT_MS;
  const solveTimeoutMs = options?.solveTimeoutMs ?? DEFAULT_SOLVE_TIMEOUT_MS;

  async function fetchAndSolve(): Promise<AltchaSolvedProof | null> {
    const ctrl = typeof AbortController !== "undefined" ? new AbortController() : null;
    let bodyTimer: ReturnType<typeof setTimeout> | null = null;
    const fetchTimer = ctrl ? setTimeout(() => ctrl.abort(), fetchTimeoutMs) : null;
    let ch: AltchaChallengeResponse;
    try {
      const res = await fetchImpl(endpoint, {
        method: "GET",
        cache: "no-store",
        ...(ctrl ? { signal: ctrl.signal } : {}),
      });
      if (res.status === 404 || res.status === 501 || !res.ok) {
        return null;
      }
      // Keep deadline enforced through body read as well as response headers.
      ch = await Promise.race([
        res.json() as Promise<AltchaChallengeResponse>,
        new Promise<never>((_, reject) => {
          bodyTimer = setTimeout(() => {
            ctrl?.abort();
            reject(new Error("challenge body timeout"));
          }, fetchTimeoutMs);
        }),
      ]);
    } catch {
      return null;
    } finally {
      if (fetchTimer) clearTimeout(fetchTimer);
      if (bodyTimer) clearTimeout(bodyTimer);
    }
    if (!ch || typeof ch.challenge !== "string" || typeof ch.salt !== "string") {
      return null;
    }
    return solveAltchaChallenge(ch, { timeoutMs: solveTimeoutMs });
  }

  function startSolve(): Promise<AltchaSolvedProof | null> {
    if (inflight) return inflight;
    inflight = fetchAndSolve()
      .then((proof) => {
        cached = proof;
        return proof;
      })
      .catch(() => null)
      .finally(() => {
        inflight = null;
      });
    return inflight;
  }

  return {
    prefetch() {
      if (cached && cached.expiresAtMs - Date.now() > EXPIRY_SAFETY_MARGIN_MS) return;
      if (inflight) return;
      void startSolve();
    },
    async consume(forceFresh = false): Promise<string | undefined> {
      if (!forceFresh && cached && cached.expiresAtMs - Date.now() > EXPIRY_SAFETY_MARGIN_MS) {
        const proof = cached;
        cached = null;
        return proof.payload;
      }
      if (forceFresh) {
        cached = null;
        inflight = null;
      }
      const proof = await startSolve();
      if (!proof) return undefined;
      cached = null;
      return proof.payload;
    },
    invalidate() {
      cached = null;
    },
  };
}

export const RETRYABLE_CHALLENGE_CODES = new Set([
  "challenge_expired",
  "challenge_upgrade_required",
  "challenge_replayed",
]);
