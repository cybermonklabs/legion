import type { ZodType } from "zod";
import { errorSchema, type Receipt, type Selection } from "../../shared/contract";
import {
  formatReadTag,
  preloadGlobal,
  type ReadTag,
  readHeader,
  revisionHeader,
  windowKey,
} from "../../shared/page-markers";
import { activityAddress } from "./address";

declare global {
  interface Window {
    /** The reads the HTML answer started, by address (`preloadScript` in server/preload.ts). */
    [preloadGlobal]?: Record<string, Promise<Response>>;
  }
}

/** The answer to the read the HTML answer started for `url`, taken once, or undefined. */
function takePreloaded(url: string): Promise<Response> | undefined {
  const started = globalThis.window?.[preloadGlobal];
  const answer = started?.[url];
  if (started && answer) delete started[url];
  return answer;
}

/** The preloaded answer, or the signal's reason when the read is cancelled first. */
async function preloadedAnswer(answer: Promise<Response>, signal: AbortSignal) {
  signal.throwIfAborted();
  const { promise: cancelled, reject } = Promise.withResolvers<never>();
  const cancel = () => reject(signal.reason);
  signal.addEventListener("abort", cancel, { once: true });
  try {
    return await Promise.race([answer, cancelled]);
  } finally {
    signal.removeEventListener("abort", cancel);
  }
}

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

async function fetchAnswer(
  send: () => Promise<Response>,
  signal: AbortSignal,
  repeatable: boolean
) {
  for (let failure = 0; ; failure++) {
    let response: Response;
    try {
      response = await send();
    } catch (error) {
      signal.throwIfAborted();
      const ms = noAnswerWaitsMs[failure];
      if (!repeatable || ms === undefined) throw error;
      await wait(ms, signal);
      continue;
    }
    return noteRevision(response);
  }
}

function sendRead(url: string, init: RequestInit, tag: ReadTag | null): Promise<Response> {
  if (!tag) return fetch(url, init);
  const headers = new Headers(init.headers);
  headers.set(readHeader, formatReadTag(tag));
  return fetch(url, { ...init, headers });
}

/** Sends or takes a tagged read, keeping the tag's role through retries. */
export function untilWarm(
  url: string,
  init: RequestInit & { signal: AbortSignal },
  tag: ReadTag
): Promise<Response> {
  return requestUntilWarm(url, init, tag);
}

/** Waits for an endpoint without a selected window, such as an Ask job or change-effect lookup. */
export function untilWarmWithoutWindow(
  url: string,
  init: RequestInit & { signal: AbortSignal }
): Promise<Response> {
  return requestUntilWarm(url, init, null);
}

/**
 * Sends the request again while the service answers 503 for a reason that ends (see above). A GET
 * that gets no answer at all (the browser's "Failed to fetch") is sent again after 250 ms and after
 * 750 ms before its error goes to the page; an HTTP error, and a request other than GET, is not sent
 * again this way. A cancelled request ends with its cancel reason.
 */
async function requestUntilWarm(
  url: string,
  init: RequestInit & { signal: AbortSignal },
  tag: ReadTag | null
): Promise<Response> {
  const { signal } = init;
  const repeatable = (init.method ?? "GET").toUpperCase() === "GET";
  const preloaded = repeatable && tag !== null ? takePreloaded(url) : undefined;
  let attempt = tag?.attempt ?? 1;
  let useStarted = preloaded !== undefined;
  function send() {
    signal.throwIfAborted();
    const current = attempt++;
    if (useStarted && preloaded) {
      useStarted = false;
      return preloadedAnswer(preloaded, signal);
    }
    return sendRead(url, init, tag && { ...tag, attempt: current });
  }
  let unavailable = 0;
  const read = Symbol(url);
  try {
    while (true) {
      const response = await fetchAnswer(send, signal, repeatable);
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
      if (error.success)
        throw new ActivityReadError(error.data.error.message, error.data.error.code);
    }
    if (response.headers.has(revisionHeader))
      for (const observe of activityRevisions) observe(null);
  }
  throw new Error(response.ok ? invalid : `The server returned HTTP ${response.status}.`);
}

/** A decoded answer stamped with the requested window, which can exceed the receipt's bounds. */
export type ActivityAnswer<T> = T & { readFor: string };

/** Reads a selection, preserving the requested window on the answer kept in the query cache. */
export async function readActivity<T extends { receipt: Receipt }>(
  path: string,
  schema: ZodType<T>,
  selection: Selection,
  signal: AbortSignal,
  query: Record<string, string>,
  tag: ReadTag
): Promise<ActivityAnswer<T>> {
  // The same address the server starts for a page's first read (`activityAddress`), so a started
  // read is taken by its address.
  const response = await untilWarm(activityAddress({ path, selection, query }), { signal }, tag);
  const result = await readActivityResponse(
    response,
    schema,
    "The server returned an invalid activity response.",
    signal
  );
  if (query.generation && query.generation !== result.receipt.generation) {
    throw new ActivityReadError("The data changed. Reload this view.", "stale_generation");
  }
  return { ...result, readFor: windowKey(selection.window) };
}
