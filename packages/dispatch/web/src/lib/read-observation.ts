export interface ObservedRead {
  readonly path: string;
  readonly bytes: number;
  readonly at: number;
}

interface LiveFrame {
  readonly bytes: number;
  readonly at: number;
}

const KEPT_MS = 60_000;

let nextRead = 0;
const inFlight = new Map<number, string>();
const reads: ObservedRead[] = [];
const frames: LiveFrame[] = [];
let lastEnd = Number.NEGATIVE_INFINITY;
let observingResources = false;
let loadBegan: number | undefined;
let loadEnded = false;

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

export function pageStillLoads(): boolean {
  if (loadEnded || loadBegan === undefined) return !loadEnded;
  loadEnded = readsAreQuiet() || performance.now() - loadBegan >= FIRST_LOAD_CAP_MS;
  return !loadEnded;
}

export function beginRead(path: string): number {
  if (pageStillLoads()) loadBegan ??= performance.now();
  nextRead += 1;
  inFlight.set(nextRead, path);
  return nextRead;
}

export function endRead(id: number, decodedBytes: number): void {
  const path = inFlight.get(id);
  if (path === undefined) return;
  inFlight.delete(id);
  noteRead(path, decodedBytes, performance.now());
}

export function noteLiveFrame(bytes: number): void {
  const at = performance.now();
  forgetOld(frames, at);
  frames.push({ at, bytes });
}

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

export function lastReadEnd(): number {
  return lastEnd;
}

export const READS_QUIET_MS = 1_500;

export const FIRST_LOAD_CAP_MS = 15_000;

export function readsAreQuiet(): boolean {
  const quietMs = performance.now() - lastEnd;
  return inFlight.size === 0 && Number.isFinite(quietMs) && quietMs >= READS_QUIET_MS;
}

export function observedBetween(
  from: number,
  to: number
): { reads: readonly ObservedRead[]; liveBytes: number } {
  let liveBytes = 0;
  for (const frame of frames) if (frame.at >= from && frame.at <= to) liveBytes += frame.bytes;
  return { liveBytes, reads: reads.filter((read) => read.at >= from && read.at <= to) };
}

export function resetReadObservation(): void {
  inFlight.clear();
  reads.length = 0;
  frames.length = 0;
  lastEnd = Number.NEGATIVE_INFINITY;
  loadBegan = undefined;
  loadEnded = false;
}
