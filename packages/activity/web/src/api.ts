import type { ZodType } from "zod";
import { errorSchema, type Receipt, type Selection, selectionParams } from "../../shared/contract";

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

// The service answers 503 "warming" while it reads its data into memory after it starts or builds
// its first data set, and 503 "model_building" to a read it answered just before that data set was
// published; 503 "unavailable" when the read worker for a request stopped, the transcript store
// refused a read, or no read worker could load the data; and 503 "busy" when a read passed its
// deadline. The read stays pending, so the page keeps its loading state, and tries again after the
// time the server names: while warming or building, until it ends; when unavailable or busy, at
// most `unavailableTries` times.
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

// A GET that got no answer at all (the browser's "Failed to fetch": the connection failed or a
// network change dropped it) is sent again after each of these waits before the page shows its
// error. An HTTP error is the server's answer and is not sent again this way, and neither is a
// request other than GET, which the first send may have carried out.
const noAnswerWaitsMs = [250, 750];

/** `fetch`, sent again after `noAnswerWaitsMs` while a GET gets no answer at all. */
async function fetchAnswer(url: string, init: RequestInit & { signal: AbortSignal }) {
  const repeatable = (init.method ?? "GET").toUpperCase() === "GET";
  for (let attempt = 0; ; attempt++) {
    try {
      return await fetch(url, init);
    } catch (error) {
      // A cancelled read ends with its reason, as a cancelled wait does.
      init.signal.throwIfAborted();
      const ms = noAnswerWaitsMs[attempt];
      if (!repeatable || ms === undefined) throw error;
      await wait(ms, init.signal);
    }
  }
}

/**
 * Sends the request again while the service answers 503 for a reason that ends (see above), and
 * while a GET gets no answer at all (see `noAnswerWaitsMs`).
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
      if (!warming && (!limitedTries.has(code ?? "") || ++unavailable > unavailableTries))
        return response;
      setWaiting(read, warming && error.success ? error.data.error.message : null);
      const seconds = Math.min(30, Math.max(1, Number(response.headers.get("Retry-After")) || 5));
      await wait(seconds * 1000, signal);
    }
  } finally {
    setWaiting(read, null);
  }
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
  const body: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const error = errorSchema.safeParse(body);
    if (error.success) throw new ActivityReadError(error.data.error.message, error.data.error.code);
    throw new Error(`The server returned HTTP ${response.status}.`);
  }
  const result = schema.safeParse(body);
  if (!result.success) throw new Error("The server returned an invalid activity response.");
  if (query.generation && query.generation !== result.data.receipt.generation) {
    throw new ActivityReadError("The data changed. Reload this view.", "stale_generation");
  }
  return result.data;
}
