/** What the page received from Dispatch: each answer's decoded body and each live-socket frame,
 *  with when it ended (`performance.now()`). The transports write it, `observeResourceReads` adds
 *  the `/api/` and `/auth/` answers the browser fetches for elements (an image artifact's `<img>`),
 *  and the first-load record (`lib/first-load.ts`) reads it. It imports nothing, so they meet only
 *  here. */

export interface ObservedRead {
  readonly path: string;
  readonly bytes: number;
  readonly at: number;
}

interface LiveFrame {
  readonly bytes: number;
  readonly at: number;
}

/** A first load ends at 15 s; what ended earlier than this before the newest entry is read by
 *  no record still open. */
const KEPT_MS = 60_000;

let nextRead = 0;
const inFlight = new Map<number, string>();
const reads: ObservedRead[] = [];
const frames: LiveFrame[] = [];
let lastEnd = Number.NEGATIVE_INFINITY;
let observingResources = false;

function forgetOld<T extends { readonly at: number }>(entries: T[], now: number): void {
  let old = 0;
  while (old < entries.length && (entries[old] as T).at < now - KEPT_MS) old += 1;
  if (old > 0) entries.splice(0, old);
}

function noteRead(path: string, bytes: number, at: number): void {
  forgetOld(reads, at);
  reads.push({ at, bytes, path });
  lastEnd = Math.max(lastEnd, at);
}

/** A read of `path` has gone out; `endRead` takes the id this answers. */
export function beginRead(path: string): number {
  nextRead += 1;
  inFlight.set(nextRead, path);
  return nextRead;
}

/** The read `id` has ended with `decodedBytes` of body received: a failed read ends too, with
 *  what arrived of its body. A read ends once. */
export function endRead(id: number, decodedBytes: number): void {
  const path = inFlight.get(id);
  if (path === undefined) return;
  inFlight.delete(id);
  noteRead(path, decodedBytes, performance.now());
}

/** One frame of the live socket arrived, `bytes` long. */
export function noteLiveFrame(bytes: number): void {
  const at = performance.now();
  forgetOld(frames, at);
  frames.push({ at, bytes });
}

/** Adds each same-origin `/api/` and `/auth/` answer the browser fetched for an element, not for
 *  a script (`fetch` or `XMLHttpRequest`, which the transports count), with its decoded body.
 *  `main.tsx` calls it once. */
export function observeResourceReads(): void {
  if (
    observingResources ||
    typeof PerformanceObserver === "undefined" ||
    PerformanceObserver.supportedEntryTypes?.includes("resource") !== true
  ) {
    return;
  }
  observingResources = true;
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries() as PerformanceResourceTiming[]) {
      if (entry.initiatorType === "fetch" || entry.initiatorType === "xmlhttprequest") continue;
      const url = new URL(entry.name);
      if (url.origin !== location.origin || !/^\/(api|auth)\//.test(url.pathname)) continue;
      noteRead(`${url.pathname}${url.search}`, entry.decodedBodySize, entry.responseEnd);
    }
  }).observe({ buffered: true, type: "resource" });
}

export function readsInFlight(): number {
  return inFlight.size;
}

/** When the latest read ended. */
export function lastReadEnd(): number {
  return lastEnd;
}

/** Every read that ended from `from` to `to`, in the order they were noted, and the bytes of the
 *  live frames that arrived then. */
export function observedBetween(
  from: number,
  to: number
): { reads: readonly ObservedRead[]; liveBytes: number } {
  let liveBytes = 0;
  for (const frame of frames) if (frame.at >= from && frame.at <= to) liveBytes += frame.bytes;
  return { liveBytes, reads: reads.filter((read) => read.at >= from && read.at <= to) };
}

/** Forgets every read and frame, for a test's next row. */
export function resetReadObservation(): void {
  inFlight.clear();
  reads.length = 0;
  frames.length = 0;
  lastEnd = Number.NEGATIVE_INFINITY;
}
