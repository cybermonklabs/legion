import type { ZodType } from "zod";
import {
  accessUnverified,
  errorSchema,
  type Receipt,
  type Selection,
  selectionParams,
  transcriptWithheldCode,
} from "../../shared/contract";

const revisionHeader = "Activity-Revision";
const unreadableBody = Symbol("unreadable Activity response body");
const activityRevisions = new Set<(revision: string | null) => void>();

export function watchActivityRevision(onUpdate: () => void): () => void {
  let first: string | undefined;
  let updated = false;
  function observe(revision: string | null) {
    if (updated) return;
    if (revision === null || (first !== undefined && revision !== first)) {
      updated = true;
      onUpdate();
    } else first = revision;
  }
  activityRevisions.add(observe);
  return () => {
    activityRevisions.delete(observe);
  };
}

function noteRevision(response: Response): Response {
  const revision = response.headers.get(revisionHeader);
  if (revision !== null) for (const observe of activityRevisions) observe(revision);
  return response;
}

export async function fetchActivity(url: string, init: RequestInit): Promise<Response> {
  return noteRevision(await fetch(url, init));
}

export class ActivityReadError extends Error {
  constructor(
    message: string,
    readonly code: string
  ) {
    super(message);
  }
}

export function isStaleGeneration(error: Error | null) {
  return error instanceof ActivityReadError && error.code === "stale_generation";
}

/** Whether a read was refused because its session's title and transcript are withheld. */
export function isTranscriptWithheld(error: unknown): error is ActivityReadError {
  return error instanceof ActivityReadError && error.code === transcriptWithheldCode;
}

/** Whether an Activity error code says access was withdrawn or could not be verified. */
export function refusesAccess(code: string) {
  return code === "access_denied" || code === accessUnverified;
}

export function isAccessRefusal(error: unknown) {
  return error instanceof ActivityReadError && refusesAccess(error.code);
}

const refusalWatchers = new Set<() => void>();

/**
 * Calls `onRefusal` each time an Activity read is refused because access was withdrawn or could not
 * be verified, whichever part of the page sent it; returns the function that stops it.
 */
export function watchAccessRefusals(onRefusal: () => void): () => void {
  refusalWatchers.add(onRefusal);
  return () => {
    refusalWatchers.delete(onRefusal);
  };
}

/** Tells each watcher that an Activity read was refused for access. */
export function noteAccessRefusal() {
  for (const onRefusal of [...refusalWatchers]) onRefusal();
}

// The service answers 503 "warming" while it reads its data into memory after it starts or builds
// its first data set, and 503 "model_building" to a read it answered just before that data set was
// published; 503 "unavailable" when the read worker for a request stopped, the transcript store
// refused a read, or no read worker could load the data; and 503 "busy" when a read passed its
// deadline. The read stays pending, so the page keeps its loading state, and tries again after the
// time the server names: while warming or building, until it ends; when unavailable or busy and
// the reply includes a positive delay, at most `unavailableTries` times.
const unavailableTries = 3;
const warmingCodes = new Set(["warming", "model_building"]);
const limitedTries = new Set(["unavailable", "busy"]);

/** Waits `ms`, or rejects with the abort reason once `signal` aborts, also before the wait starts. */
function wait(ms: number, signal: AbortSignal): Promise<void> {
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

// The server's own words while a read waits on "warming", for the shell to show: after a restart
// of the host the service builds its first data set for several minutes, and the page says so
// instead of showing an error. A read holds its words while its answer says warming; the shell
// shows the words received most recently among the reads that hold some.
const waiting = new Map<symbol, string>();
const listeners = new Set<() => void>();
let notice: string | null = null;

function setWaiting(read: symbol, words: string | null) {
  // A map keeps insertion order, so words received again move to the end.
  waiting.delete(read);
  if (words !== null) waiting.set(read, words);
  const next = [...waiting.values()].at(-1) ?? null;
  if (next === notice) return;
  notice = next;
  for (const listener of listeners) listener();
}

/** The words most recently received among the reads that wait while the service warms, or null. */
export function warmingNotice(): string | null {
  return notice;
}

/** Calls `listener` when the warming notice changes; returns the function that stops it. */
export function subscribeWarming(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

const noAnswerWaitsMs = [250, 750];

async function fetchAnswer(url: string, init: RequestInit & { signal: AbortSignal }) {
  const repeatable = (init.method ?? "GET").toUpperCase() === "GET";
  for (let attempt = 0; ; attempt++) {
    let response: Response;
    try {
      response = await fetch(url, init);
    } catch (error) {
      init.signal.throwIfAborted();
      const ms = noAnswerWaitsMs[attempt];
      if (!repeatable || ms === undefined) throw error;
      await wait(ms, init.signal);
      continue;
    }
    return noteRevision(response);
  }
}

/**
 * Sends the request again while the service answers 503 for a reason that ends (see above). A GET
 * that gets no answer at all (the browser's "Failed to fetch") is sent again after 250 ms and after
 * 750 ms before its error goes to the page; an HTTP error, and a request other than GET, is not sent
 * again this way. A cancelled request ends with its cancel reason.
 */
export async function untilWarm(
  url: string,
  init: RequestInit & { signal: AbortSignal }
): Promise<Response> {
  const { signal } = init;
  let unavailable = 0;
  const read = Symbol(url);
  try {
    while (true) {
      const response = await fetchAnswer(url, init);
      if (response.status !== 503) return response;
      const body: unknown = await response
        .clone()
        .json()
        .catch(() => null);
      const error = errorSchema.safeParse(body);
      const code = error.success ? error.data.error.code : undefined;
      const warming = warmingCodes.has(code ?? "");
      const delay = Number(response.headers.get("Retry-After"));
      if (
        !warming &&
        (!limitedTries.has(code ?? "") ||
          !Number.isFinite(delay) ||
          delay <= 0 ||
          ++unavailable > unavailableTries)
      )
        return response;
      setWaiting(read, warming && error.success ? error.data.error.message : null);
      const seconds = Math.min(30, Math.max(1, delay || 5));
      await wait(seconds * 1000, signal);
    }
  } finally {
    setWaiting(read, null);
  }
}

export async function readActivityResponse<T>(
  response: Response,
  schema: ZodType<T>,
  invalid: string,
  signal?: AbortSignal | null
): Promise<T> {
  const body: unknown = await response.json().catch(() => unreadableBody);
  signal?.throwIfAborted();
  if (body !== unreadableBody) {
    if (response.ok) {
      const result = schema.safeParse(body);
      if (result.success) return result.data;
    } else {
      const error = errorSchema.safeParse(body);
      if (error.success) {
        const { code, message } = error.data.error;
        // Each read that a withdrawal can refuse parses its answer here, page reads and Ask alike.
        if (refusesAccess(code)) noteAccessRefusal();
        throw new ActivityReadError(message, code);
      }
    }
    if (response.headers.has(revisionHeader))
      for (const observe of activityRevisions) observe(null);
  }
  throw new Error(response.ok ? invalid : `The server returned HTTP ${response.status}.`);
}

export async function readActivity<T extends { receipt: Receipt }>(
  path: string,
  schema: ZodType<T>,
  selection: Selection,
  signal: AbortSignal,
  query: Record<string, string> = {}
): Promise<T> {
  const params = selectionParams(selection);
  for (const [key, value] of Object.entries(query)) params.set(key, value);
  const response = await untilWarm(`${path}?${params}`, { signal });
  const result = await readActivityResponse(
    response,
    schema,
    "The server returned an invalid activity response.",
    signal
  );
  if (query.generation && query.generation !== result.receipt.generation) {
    throw new ActivityReadError("The data changed. Reload this view.", "stale_generation");
  }
  return result;
}
