import { HttpError, remainingRequestSeconds } from "../http";
import { checkReplicaResponse, proveReplica, ReplicaCutError } from "./replica";

export type Param = string | number | readonly Param[];
export type Params = Readonly<Record<string, Param>>;
export type StoreReader = {
  <T>(
    sql: string,
    params: Params,
    decode: (raw: unknown) => T,
    signal: AbortSignal,
    executionSeconds?: number,
    queryId?: string
  ): AsyncIterable<T>;
  proveReplica?(signal: AbortSignal): Promise<void>;
};

/** A read the store answered with an error. `storeText` keeps the start of the store's own text. */
export class StoreResponseError extends Error {
  constructor(
    readonly status: number,
    readonly clickHouseCode?: number,
    readonly storeText = ""
  ) {
    super(
      clickHouseCode === undefined
        ? `The activity store read failed (HTTP ${status}).`
        : `The activity store read failed (ClickHouse ${clickHouseCode}).`
    );
  }
}

/**
 * A read in parts whose parts for these sessions failed after their tries, while the other parts
 * were read. The reader throws it after the last part, so its caller has every row that it read.
 */
export class UnreadSessionsError extends Error {
  constructor(
    readonly sessions: readonly { host: string; sessionId: string }[],
    readonly clickHouseCode: number
  ) {
    super(
      `The activity store did not answer the read of ${sessions.length} sessions (ClickHouse ${clickHouseCode}).`
    );
  }
}

/**
 * A read in parts whose parts for these issues the store stopped, after their tries, while the
 * other parts were read. The reader throws it after the last part, so its caller has every row
 * that it read and the keys of every issue that it has none for. It is a `StoreResponseError`,
 * so a coverage note names the cause the store gave.
 */
export class UnreadIssuesError extends StoreResponseError {
  constructor(
    readonly issueKeys: readonly string[],
    cause: StoreResponseError
  ) {
    super(cause.status, cause.clickHouseCode, cause.storeText);
    this.name = "UnreadIssuesError";
    this.message = `The activity store did not answer the read of ${issueKeys.length} issue${issueKeys.length === 1 ? "" : "s"} (ClickHouse ${cause.clickHouseCode}).`;
  }
}

/**
 * Why the store does not prove a host for a read at its cut: it has no load of the host committed
 * before the cut (`no_baseline`), its loads committed before the cut differ between the check before
 * the read and the check after it (`generation_changed`), or a load of the host has started and not
 * committed at either check (`open_load`).
 */
export type HostCoverageStatus = "no_baseline" | "generation_changed" | "open_load";

/** The saved coverage reason for a host load that is still open. */
export const openLoadReason = "a load has not committed";

export interface HostCoverageRange {
  from: number;
  to: number;
  observedAt: number;
}

/**
 * A read at a cut that a required host makes unproven as a whole (`server/sources/cut-guard.ts`).
 * Its caller keeps nothing of the read: no partial total, no cursor advance. `waitedMs` is how long
 * the read waited for open loads to commit before it was refused.
 */
export class HostCoverageError extends Error {
  constructor(
    readonly hosts: readonly { host: string; status: HostCoverageStatus }[],
    readonly waitedMs = 0,
    readonly range?: HostCoverageRange
  ) {
    super(
      `The transcript store did not prove ${hosts.length} host${hosts.length === 1 ? "" : "s"} at the cut: ${hosts
        .map(({ host, status }) => `${host} (${status})`)
        .join(", ")}.`
    );
    this.name = "HostCoverageError";
  }
}

/**
 * Why a session's part of a read at a cut is unproven, each from a batch the cut did not commit: a
 * non-usage reset of its files (`reset`), a row of one of its calls that started before the cut
 * (`unproven_call`), or a newer row of the session itself (`newer_session_row`).
 */
export type SessionCoverageReason = "reset" | "unproven_call" | "newer_session_row";

/**
 * A read at a cut whose rows for these sessions a batch the cut did not commit can have changed.
 * The read gave every row it read before it threw this; its caller discards the named sessions'
 * rows or fails.
 */
export class SessionCoverageError extends Error {
  readonly keys: readonly { host: string; sessionId: string }[];
  constructor(
    readonly sessions: readonly { host: string; sessionId: string; reason: SessionCoverageReason }[]
  ) {
    const keys = new Map<string, { host: string; sessionId: string }>();
    for (const { host, sessionId } of sessions)
      keys.set(`${host}\u0000${sessionId}`, { host, sessionId });
    super(`The transcript store changed ${keys.size} sessions of the read after its cut.`);
    this.name = "SessionCoverageError";
    this.keys = [...keys.values()];
  }
}

const storeTextChars = 2_000;
const storeTextMs = 100;

async function errorText(response: Response) {
  if (!response.body) return "";
  const reader = response.body.getReader();
  const utf8 = new TextDecoder();
  let text = "";
  const late = Promise.withResolvers<null>();
  const timer = setTimeout(() => late.resolve(null), storeTextMs);
  try {
    while (text.length < storeTextChars) {
      const next = await Promise.race([reader.read(), late.promise]);
      if (next === null || next.done) break;
      text += utf8.decode(next.value, { stream: true });
    }
  } finally {
    clearTimeout(timer);
    await reader.cancel().catch(() => undefined);
  }
  return text.trim().slice(0, storeTextChars);
}

/**
 * An answer with status 200 whose rows stop before the server's own count of them (`result_rows`
 * in `X-ClickHouse-Summary`). ClickHouse sends the whole answer only after the query ends
 * (`wait_end_of_query`), and our login throws on every overflow, so a short answer can come only
 * from something between us and the server that ended the stream early. It is never a result.
 */
export class StoreIncompleteError extends Error {
  constructor(
    readonly expected: number,
    readonly received: number
  ) {
    super(`The activity store answer ended after ${received} of ${expected} rows.`);
  }
}

/**
 * A read the store's door refused (502, 503 or 504), or whose connection closed or was refused,
 * before any row came back, after the reader's last try. A request answers it with 503 and
 * `Retry-After: 2`; the browser tries three times, so it names the cause after about 6 s.
 * `cause` keeps the store's own failure.
 */
export class StoreUnavailableError extends HttpError {
  constructor(cause: unknown) {
    super(
      503,
      "unavailable",
      "The transcript store is not available. Try again in a few seconds.",
      2
    );
    this.cause = cause;
  }
}

/** Waits before each repeated try of a read that failed before it returned a row. */
export type StoreRetry = {
  delaysMs: readonly number[];
  onRetry?: (cause: unknown, attempt: number, attempts: number, delayMs: number) => void;
};

// The store's front door answers 502, 503 or 504, or drops the connection, while a replica
// restarts. Five tries over about two minutes outlast a rolling restart.
export const refreshRetryDelaysMs = [5_000, 15_000, 30_000, 60_000] as const;
// A surface step's reads share its 60 s budget with its write, so they wait 17 s at most in all:
// enough for a brief refusal at the door, not for a restart, which fails only that surface.
export const surfaceRetryDelaysMs = [2_000, 5_000, 10_000] as const;

const retryableConnectionCodes: Record<string, true> = {
  ECONNRESET: true,
  ECONNREFUSED: true,
  EPIPE: true,
  ConnectionClosed: true,
  ConnectionRefused: true,
};

function retryable(error: unknown) {
  if (error instanceof StoreResponseError)
    return error.clickHouseCode === undefined && [502, 503, 504].includes(error.status);
  const code = (error as { code?: unknown } | null)?.code;
  return typeof code === "string" && Object.hasOwn(retryableConnectionCodes, code);
}

/**
 * Recovery can defer resource limits, transport failures and answers that ended early without
 * treating invalid SQL as empty.
 */
export function isRecoveryReadFailure(error: unknown) {
  return (
    error instanceof StoreUnavailableError ||
    error instanceof StoreIncompleteError ||
    retryable(error) ||
    (error instanceof StoreResponseError &&
      [159, 202, 209, 210, 241].includes(error.clickHouseCode ?? 0))
  );
}

/**
 * What an operator needs to know about a failed read or write: the error's class and its store,
 * HTTP or SQLite code. Never the query text, an answer, or a connection's address.
 */
export function operatorCause(error: unknown): string {
  if (error instanceof ReplicaCutError) return `ReplicaCutError (${error.reason})`;
  if (error instanceof UnreadSessionsError) {
    const sessions = error.sessions.length;
    return `UnreadSessionsError (ClickHouse ${error.clickHouseCode}, ${sessions} session${sessions === 1 ? "" : "s"})`;
  }
  if (error instanceof HostCoverageError)
    return `HostCoverageError (${error.hosts.map(({ host, status }) => `${host} ${status}`).join(", ")})`;
  if (error instanceof SessionCoverageError) {
    const sessions = error.keys.length;
    return `SessionCoverageError (${sessions} session${sessions === 1 ? "" : "s"})`;
  }
  if (error instanceof StoreIncompleteError)
    return `StoreIncompleteError (${error.received} of ${error.expected} rows)`;
  if (error instanceof StoreResponseError)
    return error.clickHouseCode === undefined
      ? `StoreResponseError (HTTP ${error.status})`
      : `StoreResponseError (ClickHouse ${error.clickHouseCode})`;
  if (error instanceof StoreUnavailableError)
    return `StoreUnavailableError (${recoveryFailureSummary(error)})`;
  const code = (error as { code?: unknown } | null)?.code;
  // `name` holds the class a runtime error reports, which `constructor.name` does not: Bun's
  // SQLiteError is built from Error, and its constructor says so. A name of another shape, or
  // none, says only the value's type.
  const plainName = /^[A-Za-z_][A-Za-z0-9_]*$/;
  const reported = error instanceof Error ? error.name : "";
  const name = plainName.test(reported)
    ? reported
    : error instanceof Error
      ? "Error"
      : typeof error;
  return typeof code === "string" && plainName.test(code) ? `${name} (${code})` : name;
}

/** Identifies a store failure without exposing a response body or connection details. */
export function recoveryFailureSummary(error: unknown) {
  const cause = error instanceof StoreUnavailableError ? error.cause : error;
  if (cause instanceof StoreIncompleteError) return "answer ended early";
  if (cause instanceof StoreResponseError)
    return cause.clickHouseCode === undefined
      ? `HTTP ${cause.status}`
      : `ClickHouse ${cause.clickHouseCode}`;
  const code = (cause as { code?: unknown } | null)?.code;
  if (typeof code === "string" && Object.hasOwn(retryableConnectionCodes, code)) return code;
  return "Store transport unavailable";
}

/** Waits `ms`, or rejects with the abort reason once `signal` aborts, also before the wait starts. */
export function wait(ms: number, signal: AbortSignal): Promise<void> {
  signal.throwIfAborted();
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  const abort = () => {
    clearTimeout(timer);
    reject(signal.reason);
  };
  const timer = setTimeout(() => {
    signal.removeEventListener("abort", abort);
    resolve();
  }, ms);
  signal.addEventListener("abort", abort, { once: true });
  return promise;
}

export const defaultExecutionSeconds = 30;
const transportMarginMs = 10;

function escapeParam(value: string) {
  return value
    .replaceAll("\\", "\\\\")
    .replaceAll("'", "\\'")
    .replaceAll("\t", "\\t")
    .replaceAll("\r", "\\r")
    .replaceAll("\n", "\\n")
    .replaceAll("\0", "\\0");
}

function format(value: Param, nested = false): string {
  if (typeof value === "number") return String(value);
  if (typeof value === "string") return nested ? `'${escapeParam(value)}'` : escapeParam(value);
  return `[${value.map((item) => format(item, true)).join(",")}]`;
}

/** The largest form field the store takes; a request with a longer one is refused whole. */
export const formFieldLimitBytes = 128 * 1024;

/**
 * How far back each incremental read starts before its previous cut. A row's stamp
 * (`transcripts.loads.loaded_at`, `events.issue_sessions.version`, a Dispatch event's
 * `written_at`) is set at or before its insert, on whichever replica took it, and the replica this
 * login reads may show it later; the store gives no upper bound on that delay. A read that starts
 * this far back reads such a row once it is visible within the margin; the rows it reads again
 * replace the same keys.
 */
export const storeVisibilityMarginMs = 15 * 60_000;

/**
 * Where an incremental read whose lower bound is a store stamp starts: `storeVisibilityMarginMs`
 * before the previous cut `previous`, so a row the replica showed only after that cut is read now,
 * and never before 0, where a read takes everything.
 */
export function visibleSince(previous: number) {
  return Math.max(0, previous - storeVisibilityMarginMs);
}

/**
 * Splits `items` into consecutive parts whose array parameter, each item sent as `param(item)`,
 * stays within the store's form-field limit as the reader encodes it. A read of a list of keys
 * runs once per part; its caller keeps nothing until every part has succeeded.
 */
export function* partsWithinFieldLimit<T>(
  items: readonly T[],
  param: (item: T) => Param,
  limitBytes = formFieldLimitBytes
): Generator<T[]> {
  let part: T[] = [];
  let bytes = 2;
  for (const item of items) {
    const size = Buffer.byteLength(format(param(item), true));
    if (size + 2 > limitBytes)
      throw new RangeError("One key alone passes the store's form-field limit.");
    const added = (part.length > 0 ? 1 : 0) + size;
    if (bytes + added > limitBytes) {
      yield part;
      part = [];
      bytes = 2;
    }
    bytes += (part.length > 0 ? 1 : 0) + size;
    part.push(item);
  }
  if (part.length > 0) yield part;
}

/** `result_rows` of an `X-ClickHouse-Summary` header, or undefined when it is absent or unreadable. */
function resultRows(summary: string | null): number | undefined {
  if (summary === null) return undefined;
  try {
    const value = (JSON.parse(summary) as { result_rows?: unknown }).result_rows;
    const rows = typeof value === "string" && /^\d+$/.test(value) ? Number(value) : value;
    return typeof rows === "number" && Number.isSafeInteger(rows) && rows >= 0 ? rows : undefined;
  } catch {
    return undefined;
  }
}

export function createReader(
  env: NodeJS.ProcessEnv,
  options: { retry?: StoreRetry } = {}
): StoreReader {
  const url = new URL(env.TRANSCRIPT_STORE_URL ?? env.ACTIVITY_TRANSCRIPT_STORE_URL ?? "");
  const tokenFile = env.TRANSCRIPT_STORE_TOKEN_FILE;
  const identityUrl = env.ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL;
  if (url.username || url.password || !["https:", "http:"].includes(url.protocol)) {
    throw new Error("Use an HTTP or HTTPS activity store URL without embedded credentials.");
  }
  if (tokenFile && identityUrl) throw new Error("Configure one activity store identity.");
  url.searchParams.set("database", "transcripts");
  url.searchParams.set("default_format", "JSONEachRow");
  url.searchParams.set("readonly", "1");
  url.searchParams.set("wait_end_of_query", "1");
  url.searchParams.set("max_memory_usage", "1500000000");
  url.searchParams.set("max_execution_time", String(defaultExecutionSeconds));

  const { retry } = options;
  // A failure after the first row would repeat rows the caller has already taken.
  const read: StoreReader = async function* read<T>(
    sql: string,
    params: Params,
    decode: (raw: unknown) => T,
    signal: AbortSignal,
    executionSeconds = defaultExecutionSeconds,
    queryId?: string
  ): AsyncIterable<T> {
    const attempts = (retry?.delaysMs.length ?? 0) + 1;
    for (let attempt = 1; ; attempt++) {
      let returnedRows = false;
      try {
        // A retried read is a separate execution in the store's query log, so it gets its own ID.
        const id = queryId && attempt > 1 ? `${queryId}-retry${attempt}` : queryId;
        for await (const row of readOnce(sql, params, decode, signal, executionSeconds, id)) {
          returnedRows = true;
          yield row;
        }
        return;
      } catch (error) {
        const delayMs = retry?.delaysMs[attempt - 1];
        if (returnedRows || signal.aborted || !retryable(error)) throw error;
        if (delayMs === undefined) throw new StoreUnavailableError(error);
        retry?.onRetry?.(error, attempt, attempts, delayMs);
        await wait(delayMs, signal);
      }
    }
  };
  read.proveReplica = (signal) => proveReplica(read, signal);
  return read;

  async function* readOnce<T>(
    sql: string,
    params: Params,
    decode: (raw: unknown) => T,
    signal: AbortSignal,
    executionSeconds: number,
    queryId: string | undefined
  ): AsyncIterable<T> {
    signal.throwIfAborted();
    if (!Number.isFinite(executionSeconds) || executionSeconds < 1)
      throw new RangeError("Use a finite store execution limit of at least one second.");
    const body = new FormData();
    body.set("query", sql);
    for (const [key, value] of Object.entries(params)) body.set(`param_${key}`, format(value));
    const headers = new Headers();
    try {
      let token: string | undefined;
      if (tokenFile) token = await Bun.file(tokenFile).text();
      if (identityUrl) {
        const response = await fetch(identityUrl, {
          headers: { "Metadata-Flavor": "Google" },
          signal,
          redirect: "error",
        });
        if (!response.ok) throw new Error("The activity store identity request failed.");
        token = await response.text();
      }
      if (token !== undefined) {
        if (!token.trim()) throw new Error("The activity store identity is empty.");
        headers.set("Authorization", `Bearer ${token.trim()}`);
      }
      // Credential retrieval also uses the request budget. ClickHouse treats zero as unlimited.
      const remainingSeconds = remainingRequestSeconds(signal, transportMarginMs);
      const cap = Math.min(defaultExecutionSeconds, Math.floor(executionSeconds), remainingSeconds);
      const endpoint = cap === defaultExecutionSeconds && !queryId ? url : new URL(url);
      if (cap !== defaultExecutionSeconds)
        endpoint.searchParams.set("max_execution_time", String(cap));
      if (queryId) endpoint.searchParams.set("query_id", queryId);
      const response = await fetch(endpoint, {
        method: "POST",
        body,
        headers,
        signal,
        redirect: "error",
      });
      if (!response.ok || response.headers.has("X-ClickHouse-Exception-Code") || !response.body) {
        const code = response.headers.get("X-ClickHouse-Exception-Code");
        throw new StoreResponseError(
          response.status,
          code && /^\d+$/.test(code) ? Number(code) : undefined,
          await errorText(response)
        );
      }
      try {
        checkReplicaResponse(response);
      } catch (cause) {
        await response.body.cancel().catch(() => undefined);
        throw cause;
      }
      // The server's own count of the answer's rows, when the door passes it on (it does).
      const expected = resultRows(response.headers.get("X-ClickHouse-Summary"));
      let received = 0;
      const reader = response.body.getReader();
      const utf8 = new TextDecoder("utf-8", { fatal: true });
      let pending = "";
      try {
        while (true) {
          signal.throwIfAborted();
          const next = await reader.read();
          if (next.done) break;
          pending += utf8.decode(next.value, { stream: true });
          let start = 0;
          for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n", start)) {
            signal.throwIfAborted();
            if (end > start) {
              received++;
              yield decode(JSON.parse(pending.slice(start, end)));
            }
            start = end + 1;
          }
          pending = pending.slice(start);
        }
        pending += utf8.decode();
        signal.throwIfAborted();
        if (pending.trim()) {
          received++;
          yield decode(JSON.parse(pending));
        }
        signal.throwIfAborted();
        if (expected !== undefined && received !== expected)
          throw new StoreIncompleteError(expected, received);
      } finally {
        await reader.cancel().catch(() => undefined);
      }
    } catch (error) {
      signal.throwIfAborted();
      if (error instanceof SyntaxError)
        throw new Error("The activity store returned invalid JSON.");
      throw error;
    }
  }
}
