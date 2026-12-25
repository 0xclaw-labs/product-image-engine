// SSO BFF 共享纯策略:一次性 code 形态校验、防开放重定向安全站内路径、客户端 IP 提取。
// 令牌与 code 绝不入日志,也不拼接进任何重定向 URL。

const MAX_CODE_LENGTH = 512;
const MAX_NEXT_LENGTH = 2048;
const DUMMY_ORIGIN = "https://product-image-sso.invalid";

/** 一次性 SSO code 仅做不透明可见 ASCII 形态校验(1..512)。 */
export function opaqueSsoCode(raw: unknown): string | null {
  if (typeof raw !== "string") return null;
  const code = raw.trim();
  if (code.length === 0 || code.length > MAX_CODE_LENGTH) return null;
  if (!/^[A-Za-z0-9._~-]+$/.test(code)) return null;
  return code;
}

/** 可选的 identity 绑定目标 id(如 ti-product-image-web);非 slug 一律忽略。 */
export function safeIdentityReturnTarget(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const value = raw.trim();
  if (!/^[a-z0-9][a-z0-9-]{1,62}[a-z0-9]$/.test(value)) return undefined;
  return value;
}

/**
 * 严格校验站内相对跳转路径,防开放重定向与 /api 自环:
 * - 只接受单 `/` 开头的站内路径;
 * - 拒绝外域、协议相对 `//`、反斜杠 `\`、控制字符及百分号编码控制字符(`%00`–`%1f`/`%7f`)、
 *   百分号编码斜杠(`%2f`/`%5c`)、规范化后连续斜杠(`//`)与 `/api` 前缀;
 * - 非法或缺省统一回落到 fallback(默认 `/`)。
 */
export function safeNextPath(
  raw: string | null | undefined,
  fallback = "/",
): string {
  if (typeof raw !== "string") return fallback;
  const value = raw.trim();
  if (value === "" || value.length > MAX_NEXT_LENGTH) return fallback;
  if (/[\u0000-\u001f\u007f]/.test(value)) return fallback;
  if (/%(?:0[0-9a-f]|1[0-9a-f]|7f)/i.test(value)) return fallback;
  if (value.includes("\\")) return fallback;
  if (!value.startsWith("/") || value.startsWith("//")) return fallback;
  if (/(?:^|\/)(?:%2f|%5c)/i.test(value)) return fallback;
  try {
    const parsed = new URL(value, DUMMY_ORIGIN);
    if (parsed.origin !== DUMMY_ORIGIN) return fallback;
    if (!parsed.pathname.startsWith("/") || parsed.pathname.includes("//")) {
      return fallback;
    }
    if (/(?:^|\/)(?:%2f|%5c)/i.test(parsed.pathname)) return fallback;
    if (parsed.pathname === "/api" || parsed.pathname.startsWith("/api/")) {
      return fallback;
    }
    return `${parsed.pathname}${parsed.search}${parsed.hash}`;
  } catch {
    return fallback;
  }
}

/** 按 `next` 优先、`return_to` 次之提取并校验站内安全落点(重名 HPP 参数统一回落 fallback)。 */
export function pickSafeNextPath(
  searchParams: URLSearchParams,
  fallback = "/",
): string {
  const nextAll = searchParams.getAll("next");
  if (nextAll.length > 1) return fallback;
  const rawNext = nextAll[0] ?? null;
  if (rawNext !== null && rawNext.trim() !== "") {
    return safeNextPath(rawNext, fallback);
  }
  const returnAll = searchParams.getAll("return_to");
  if (returnAll.length > 1) return fallback;
  const rawReturnTo = returnAll[0] ?? null;
  if (rawReturnTo !== null && rawReturnTo.trim() !== "") {
    return safeNextPath(rawReturnTo, fallback);
  }
  return fallback;
}

/** 提取客户端首跳 IP(用于转发给 Go → identity 限流键,防 loopback 单源折叠)。 */
export function clientIPOf(req: Request): string | undefined {
  const raw =
    req.headers.get("x-forwarded-for") ?? req.headers.get("x-real-ip") ?? "";
  const first = raw.split(",")[0]?.trim() ?? "";
  if (first === "" || first.length > 128 || /[\r\n]/.test(first)) {
    return undefined;
  }
  return first;
}
