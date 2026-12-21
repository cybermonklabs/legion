/**
 * Dispatch's clock as this page knows it: how far it runs ahead of the page's own clock, read
 * from the `Date` of each stored read of a session's conversation (`listAgentMessages`). A
 * response's `Date` is never ahead of Dispatch's clock when the response arrives, since Dispatch
 * writes it before the body and in whole seconds, so the largest offset seen is the nearest, and
 * a time read from it is never later than Dispatch's own.
 */
let offset: number | undefined;
/** Dispatch's time when the page last read its clock. */
let readAt: number | undefined;
const listeners = new Set<() => void>();

/** Takes Dispatch's time `dispatchAt`, as a response that arrived at the page's `receivedAt`
 *  gave it. */
export function noteDispatchTime(dispatchAt: number, receivedAt: number): void {
  const seen = dispatchAt - receivedAt;
  if (!Number.isFinite(seen)) return;
  if (offset === undefined || seen > offset) offset = seen;
  readAt = receivedAt + offset;
  for (const listener of listeners) listener();
}

/** Dispatch's time when the page last read its clock, or undefined before any read gave it. */
export function dispatchClockRead(): number | undefined {
  return readAt;
}

/** Dispatch's time now, in epoch milliseconds, or undefined before any read gave it. */
export function dispatchNow(): number | undefined {
  return offset === undefined ? undefined : Date.now() + offset;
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
  readAt = undefined;
}
