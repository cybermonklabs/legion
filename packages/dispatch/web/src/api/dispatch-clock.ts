/**
 * Dispatch's clock as this page knows it: how far it runs ahead of the page's own clock, read
 * from the `Date` of each stored read of a session's conversation (`listAgentMessages`). A
 * response's `Date` is never ahead of Dispatch's clock when the response arrives, since Dispatch
 * writes it before the body and in whole seconds, so the largest offset seen is the nearest, and
 * a time read from it is never later than Dispatch's own. The page's own clock is its monotonic
 * one: `Date.now()` steps when the system clock is set, and a step forward would run the page
 * ahead of Dispatch.
 */
let offset: number | undefined;
const listeners = new Set<() => void>();

function pageNow(): number {
  return performance.timeOrigin + performance.now();
}

/** Takes Dispatch's time `dispatchAt`, as a response that arrived just now gave it. */
export function noteDispatchTime(dispatchAt: number): void {
  const seen = dispatchAt - pageNow();
  if (!Number.isFinite(seen)) return;
  if (offset === undefined || seen > offset) offset = seen;
  for (const listener of listeners) listener();
}

/** Dispatch's time now, in epoch milliseconds, or undefined before any read gave it. */
export function dispatchNow(): number | undefined {
  return offset === undefined ? undefined : pageNow() + offset;
}

/** Calls `listener` each time the page reads Dispatch's clock. */
export function subscribeDispatchClock(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Forgets Dispatch's clock. The unit suite's preload calls it after each test, so no test reads
 *  the clock another one set. */
export function resetDispatchClock(): void {
  offset = undefined;
}
