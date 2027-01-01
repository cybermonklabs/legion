import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { dispatchWithoutFile } from "./dispatch-commands/host-session";
import type { ActiveDispatchConfig } from "./dispatch-config";
import {
  type DeadlineTimer,
  defaultDeadlineTimer,
  errorSuffix,
  raceAbort,
} from "./dispatch-launcher-cli-shared";
import {
  isAnswerNotKept,
  isFinalAnswer,
  isHistoricalStatus,
  isKeyCommitted,
  type SavedAnswer,
  saveAnswer,
} from "./dispatch-saved-request";
export async function resolveWorkerCredential(
  env: Readonly<Record<string, string | undefined>>,
  session: string | undefined
): Promise<{ readonly config: ActiveDispatchConfig } | { readonly reason: string }> {
  const resolution = await dispatchWithoutFile(env, session);
  if (resolution.enabled) return { config: resolution };
  if (env["DISPATCH_TOKEN"] === "") {
    return { reason: "no credential (DISPATCH_TOKEN is not set or empty)" };
  }
  return {
    reason:
      env["DISPATCH_URL"] === undefined
        ? "DISPATCH_URL is not set"
        : `dispatch config: ${resolution.error ?? resolution.notice}`,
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
      readonly reason?: string;
      readonly status?: number;
      readonly missingKey?: boolean;
      readonly detail: string;
      readonly code?: string;
      readonly sent?: boolean;
    }
  | { readonly kind: "no-answer"; readonly detail: string; readonly sent?: boolean }
  | { readonly kind: "historical"; readonly detail: string; readonly sent?: boolean };

const SEND_TIMEOUT_MS = 30_000;

export interface SendToDispatchArgs {
  readonly method: string;
  readonly path: string;
  readonly key: string;
  readonly body: string;
  readonly savedDir: string;
  readonly config: () => ReturnType<typeof resolveWorkerCredential>;
  readonly fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  readonly timerImpl?: DeadlineTimer;
}

export async function sendToDispatch(args: SendToDispatchArgs): Promise<SendOutcome> {
  const controller = new AbortController();
  const timer = (args.timerImpl ?? defaultDeadlineTimer).schedule(SEND_TIMEOUT_MS, () =>
    controller.abort()
  );
  try {
    return await sendWithDeadline(args, controller.signal);
  } finally {
    timer.cancel();
  }
}

async function sendWithDeadline(
  args: SendToDispatchArgs,
  signal: AbortSignal
): Promise<SendOutcome> {
  const { method, path, key, body, savedDir } = args;
  let config: ActiveDispatchConfig;
  try {
    const login = await raceAbort(args.config(), signal);
    if ("reason" in login) return { kind: "no-answer", detail: login.reason };
    config = login.config;
  } catch (error) {
    return {
      kind: "no-answer",
      detail: signal.aborted
        ? "send timed out"
        : `cannot read the worker login${errorSuffix(error)}`,
    };
  }
  const credential = config.credential;
  const secrets = new Set<string>();

  function redact(text: string): string {
    text = text.replace(/\p{Cc}/gu, "");
    for (const s of secrets) {
      text = text.replaceAll(s, "[REDACTED]");
    }
    return text;
  }

  const fetchFn = args.fetchImpl ?? fetch;
  const url = `${config.url}${path}`;

  let credHeaders: Readonly<Record<string, string>>;
  try {
    signal.throwIfAborted();
    credHeaders = await raceAbort(
      Promise.resolve(credential.headers(method, url, undefined, signal)),
      signal
    );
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
    signal.throwIfAborted();
    response = await raceAbort(
      fetchFn(url, {
        method,
        headers: reqHeaders,
        body,
        redirect: "manual",
        keepalive: false,
        signal,
      }),
      signal
    );
  } catch {
    if (signal.aborted) {
      return { kind: "no-answer", detail: "send timed out" };
    }
    return { kind: "no-answer", detail: "send failed" };
  }

  let responseBody: string;
  try {
    responseBody = await raceAbort(response.text(), signal);
    signal.throwIfAborted();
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
  const v2 = parseV2Error(responseBody);
  const responseCode = v2.code?.trim() ? v2.code : undefined;
  const detail = v2.error === undefined ? undefined : redact(v2.error);
  if (response.status >= 300 && response.status < 400)
    return { kind: "no-answer", detail: `HTTP ${response.status}: redirect` };
  if (response.status === 401) {
    const parts = ["HTTP 401"];
    if (responseCode !== undefined) parts.push(redact(responseCode));
    if (detail !== undefined) parts.push(detail);
    if (responseKey === null) parts.push("(no key echo)");
    return { kind: "no-answer", detail: parts.join(": ") };
  }

  if (response.status === 403 && responseCode !== undefined) {
    const parts = ["HTTP 403"];
    parts.push(redact(responseCode));
    if (detail !== undefined) parts.push(detail);
    if (responseKey === null) parts.push("(no key echo)");
    return {
      kind: "not-yet",
      detail: parts.join(": "),
      code: redact(responseCode),
      reason: detail,
      status: response.status,
      missingKey: responseKey === null,
    };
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
      const parts = [`HTTP ${response.status}`];
      if (responseCode !== undefined) parts.push(redact(responseCode));
      if (detail !== undefined) parts.push(detail);
      parts.push("(no key echo)");
      return {
        kind: "not-yet",
        detail: parts.join(": "),
        code: redact(responseCode),
        reason: detail,
        status: response.status,
        missingKey: responseKey === null,
      };
    }
    return { kind: "no-answer", detail: "response did not echo the request key" };
  }

  if (isKeyCommitted(response.status, responseCode)) {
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
  if (isAnswerNotKept(response.status, responseCode)) {
    return { kind: "not-yet", detail: "answer not kept", code: "ANSWER_NOT_KEPT", sent: true };
  }

  function leaksSecret(value: unknown): boolean {
    if (typeof value === "string") {
      const visible = value.replace(/\p{Cc}/gu, "");
      return [...secrets].some((s) => value.includes(s) || visible.includes(s));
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

  if (!isFinalAnswer(response.status, responseCode)) {
    const parts = [`HTTP ${response.status}`];
    if (responseCode !== undefined) parts.push(redact(responseCode));
    if (detail !== undefined) parts.push(detail);
    return {
      kind: "not-yet",
      detail: parts.join(": "),
      code: responseCode !== undefined ? redact(responseCode) : undefined,
      reason: detail,
      status: response.status,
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
