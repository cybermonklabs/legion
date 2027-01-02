import { type ZodType, z } from "zod";
import { errorSchema, type Receipt, type Selection, selectionParams } from "../../shared/contract";

// A refusal under `/api/v2` is an RFC 9457 problem whose upper-case `code` names the same
// condition as the old routes' lower-case one, and whose `detail` is the server's words.
const problemSchema = z.object({ code: z.string().min(1), detail: z.string().min(1) });

/** The code and words of a refusal in either shape, or null when the body is neither. */
function refusalOf(body: unknown): { code: string; message: string } | null {
  const error = errorSchema.safeParse(body);
  if (error.success) return error.data.error;
  const problem = problemSchema.safeParse(body);
  return problem.success
    ? { code: problem.data.code.toLowerCase(), message: problem.data.detail }
    : null;
}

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
 * again this way. A cancelled request ends with its cancel reason. With `onWarming`, the read's
 * words while the service warms go to it, and null once they stop, instead of to the shell's notice,
 * so a page that shows them itself does not show them twice.
 */
export async function untilWarm(
  url: string,
  {
    onWarming,
    ...init
  }: RequestInit & { signal: AbortSignal; onWarming?: (words: string | null) => void }
): Promise<Response> {
  const { signal } = init;
  let unavailable = 0;
  const read = Symbol(url);
  const report = onWarming ?? ((words: string | null) => setWaiting(read, words));
  try {
    while (true) {
      const response = await fetchAnswer(url, init);
      if (response.status !== 503) return response;
      const body: unknown = await response
        .clone()
        .json()
        .catch(() => null);
      const refusal = refusalOf(body);
      const code = refusal?.code;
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
      const seconds = Math.min(30, Math.max(1, delay || 5));
      // While warming, the server's own words say what it reads. A busy server has not started
      // this read, so the page must not say that it reads.
      report(
        warming && refusal
          ? refusal.message
          : code === "busy"
            ? `The server is busy, so this read has not started. This page asks again in ${seconds} s.`
            : null
      );
      await wait(seconds * 1000, signal);
    }
  } finally {
    report(null);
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
      const refusal = refusalOf(body);
      if (refusal) throw new ActivityReadError(refusal.message, refusal.code);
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
