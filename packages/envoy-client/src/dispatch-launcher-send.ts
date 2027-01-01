import {
  answerNotKept,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_REPLAYED_HEADER,
  retriesUnderKey,
} from "@legion/contracts/dispatch-api-constants";
import {
  type ActiveDispatchConfig,
  type DispatchEnvironment,
  dispatchSettings,
} from "./dispatch-config";
import { isHistoricalStatus, type SavedAnswer, saveAnswer } from "./dispatch-saved-request";
import type { EnvoyConfig } from "./envoy-config";

const NO_FILE: EnvoyConfig = {
  kind: "read",
  path: "",
  dispatch: {},
  envoy: {},
  checkout: null,
  missing: null,
  warnings: [],
};

export async function resolveWorkerCredential(
  env: Readonly<Record<string, string | undefined>>,
  session: string | undefined,
  command: string
): Promise<{ readonly config: ActiveDispatchConfig } | { readonly reason: string }> {
  const resolution = await dispatchSettings(env as DispatchEnvironment, NO_FILE, {
    session,
    tokenFiles: true,
  });
  if (resolution.enabled) return { config: resolution };
  if (env["DISPATCH_TOKEN"] === "") {
    return { reason: "no credential (DISPATCH_TOKEN is not set or empty)" };
  }
  return {
    reason:
      env["DISPATCH_URL"] === undefined
        ? "DISPATCH_URL is not set"
        : `dispatch ${command}: dispatch config: ${resolution.error ?? resolution.notice}`,
  };
}

interface V2ErrorBody {
  readonly error: string | undefined;
  readonly code: string | undefined;
}

export function parseV2Error(bodyText: string): V2ErrorBody {
  try {
    const parsed: unknown = JSON.parse(bodyText);
    if (typeof parsed === "object" && parsed !== null) {
      const obj = parsed as Record<string, unknown>;
      return {
        error: typeof obj["error"] === "string" ? obj["error"] : undefined,
        code: typeof obj["code"] === "string" ? obj["code"] : undefined,
      };
    }
  } catch {}
  return { error: undefined, code: undefined };
}

export type SendOutcome =
  | {
      readonly kind: "final";
      readonly status: number;
      readonly body: string;
      readonly code?: string;
      readonly saveError?: string;
      readonly sent?: boolean;
    }
  | {
      readonly kind: "not-yet";
      readonly detail: string;
      readonly code?: string;
      readonly sent?: boolean;
    }
  | { readonly kind: "no-answer"; readonly detail: string; readonly sent?: boolean }
  | { readonly kind: "historical"; readonly detail: string; readonly sent?: boolean };

export const SEND_TIMEOUT_MS = 30_000;

export interface SendToDispatchArgs {
  readonly method: string;
  readonly path: string;
  readonly key: string;
  readonly body: string;
  readonly savedDir: string;
  readonly config: ActiveDispatchConfig;
  readonly fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  readonly timeoutMs?: number;
}

export async function sendToDispatch(args: SendToDispatchArgs): Promise<SendOutcome> {
  const { method, path, key, body, savedDir, config } = args;
  const credential = config.credential;
  const secrets = new Set<string>();

  function redact(text: string): string {
    for (const s of secrets) {
      text = text.replaceAll(s, "[REDACTED]");
    }
    return text;
  }

  const fetchFn = args.fetchImpl ?? fetch;
  const url = `${config.url}${path}`;
  const timeoutMs = args.timeoutMs ?? SEND_TIMEOUT_MS;

  const signal = AbortSignal.timeout(timeoutMs);

  let credHeaders: Readonly<Record<string, string>>;
  try {
    credHeaders = await credential.headers(method, url, undefined, signal);
  } catch {
    if (signal.aborted) {
      return { kind: "no-answer", detail: "send timed out" };
    }
    return { kind: "no-answer", detail: "credential failed" };
  }
  const currentSecret = credential.secret();
  if (currentSecret !== "") secrets.add(currentSecret);

  let response: Response;
  try {
    const reqHeaders = new Headers({ "Content-Type": "application/json" });
    for (const [hk, hv] of Object.entries(credHeaders)) {
      reqHeaders.set(hk, hv);
    }
    reqHeaders.set(IDEMPOTENCY_KEY_HEADER, key);
    response = await fetchFn(url, {
      method,
      headers: reqHeaders,
      body,
      redirect: "manual",
      signal,
    });
  } catch {
    if (signal.aborted) {
      return { kind: "no-answer", detail: "send timed out" };
    }
    return { kind: "no-answer", detail: "send failed" };
  }

  let responseBody: string;
  try {
    responseBody = await response.text();
  } catch {
    const earlyKey = response.headers.get(IDEMPOTENCY_KEY_HEADER);
    const reached = earlyKey === key;
    if (signal.aborted) {
      if (reached) {
        return { kind: "no-answer", detail: "response body timed out", sent: true };
      }
      return { kind: "no-answer", detail: "response body timed out" };
    }
    return { kind: "no-answer", detail: "response interrupted", sent: reached || undefined };
  }

  const responseKey = response.headers.get(IDEMPOTENCY_KEY_HEADER);
  const replayed = response.headers.get(IDEMPOTENCY_REPLAYED_HEADER) === "?1";

  let responseCode: string | undefined;
  try {
    const parsed: unknown = JSON.parse(responseBody);
    if (typeof parsed === "object" && parsed !== null && "code" in parsed) {
      const c = (parsed as { code?: unknown }).code;
      if (typeof c === "string" && c.trim() !== "") responseCode = c;
    }
  } catch {}

  if (response.status === 401) {
    const v2 = parseV2Error(responseBody);
    const detail = v2.error !== undefined ? redact(v2.error) : undefined;
    const parts = ["HTTP 401"];
    if (responseCode !== undefined) parts.push(redact(responseCode));
    if (detail !== undefined) parts.push(detail);
    if (responseKey === null) parts.push("(no key echo)");
    return { kind: "no-answer", detail: parts.join(": ") };
  }

  if (response.status === 403 && responseCode !== undefined) {
    const v2 = parseV2Error(responseBody);
    const detail = v2.error !== undefined ? redact(v2.error) : undefined;
    const parts = ["HTTP 403"];
    parts.push(redact(responseCode));
    if (detail !== undefined) parts.push(detail);
    if (responseKey === null) parts.push("(no key echo)");
    return { kind: "not-yet", detail: parts.join(": "), code: redact(responseCode) };
  }

  if (response.status === 408 || response.status === 429) {
    return { kind: "no-answer", detail: `HTTP ${response.status}` };
  }
  if (response.status === 409 && responseCode === "KEY_IN_FLIGHT") {
    return { kind: "no-answer", detail: "HTTP 409: KEY_IN_FLIGHT" };
  }

  if (
    (response.status === 502 || response.status === 503 || response.status === 504) &&
    responseCode === undefined
  ) {
    return { kind: "no-answer", detail: `HTTP ${response.status}: no Dispatch code` };
  }
  if (responseKey !== key) {
    if (responseKey === null && responseCode !== undefined) {
      const v2 = parseV2Error(responseBody);
      const detail = v2.error !== undefined ? redact(v2.error) : undefined;
      const parts = [`HTTP ${response.status}`];
      if (responseCode !== undefined) parts.push(redact(responseCode));
      if (detail !== undefined) parts.push(detail);
      parts.push("(no key echo)");
      return { kind: "not-yet", detail: parts.join(": "), code: redact(responseCode) };
    }
    return { kind: "no-answer", detail: "response did not echo the request key" };
  }

  if (response.status === 409 && responseCode === "KEY_COMMITTED") {
    return {
      kind: "not-yet",
      detail: "key committed but answer not available",
      code: "KEY_COMMITTED",
      sent: true,
    };
  }

  let parsedResponseBody: unknown;
  try {
    parsedResponseBody = JSON.parse(responseBody);
  } catch {
    parsedResponseBody = undefined;
  }
  if (answerNotKept(response.status, replayed, parsedResponseBody)) {
    return { kind: "not-yet", detail: "answer not kept", code: "ANSWER_NOT_KEPT", sent: true };
  }

  function leaksSecret(value: unknown): boolean {
    if (typeof value === "string") {
      return [...secrets].some((s) => value.includes(s));
    }
    if (Array.isArray(value)) {
      return value.some(leaksSecret);
    }
    if (typeof value === "object" && value !== null) {
      return Object.keys(value).some(leaksSecret) || Object.values(value).some(leaksSecret);
    }
    return false;
  }
  const bodyLeaks =
    secrets.size > 0 &&
    ([...secrets].some((s) => responseBody.includes(s)) || leaksSecret(parsedResponseBody));
  const codeLeaks =
    responseCode !== undefined &&
    secrets.size > 0 &&
    [...secrets].some((s) => responseCode.includes(s));
  if (bodyLeaks || codeLeaks) {
    return { kind: "no-answer", detail: "response contained credential", sent: true };
  }

  if (retriesUnderKey(response.status, responseCode)) {
    const v2 = parseV2Error(responseBody);
    const detail = v2.error !== undefined ? redact(v2.error) : undefined;
    const parts = [`HTTP ${response.status}`];
    if (responseCode !== undefined) parts.push(redact(responseCode));
    if (detail !== undefined) parts.push(detail);
    return {
      kind: "not-yet",
      detail: parts.join(": "),
      code: responseCode !== undefined ? redact(responseCode) : undefined,
      sent: true,
    };
  }

  if (response.status === 200 && isHistoricalStatus(responseBody)) {
    return {
      kind: "historical",
      detail:
        "Dispatch kept the report but it does not count toward the task because the launch is over",
      sent: true,
    };
  }
  const answer: SavedAnswer = {
    status: response.status,
    body: responseBody,
    at: new Date().toISOString(),
  };
  try {
    saveAnswer(savedDir, key, answer);
  } catch {
    return {
      kind: "final",
      status: response.status,
      body: responseBody,
      code: responseCode,
      sent: true,
      saveError: "answer save failed",
    };
  }

  return {
    kind: "final",
    status: response.status,
    body: responseBody,
    code: responseCode,
    sent: true,
  };
}
