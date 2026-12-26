let offset: number | undefined;
const listeners = new Set<() => void>();

function pageNow(): number {
  return performance.timeOrigin + performance.now();
}

export function noteDispatchTime(dispatchAt: number): void {
  const seen = dispatchAt - pageNow();
  if (!Number.isFinite(seen)) return;
  if (offset === undefined || seen > offset) offset = seen;
  for (const listener of listeners) listener();
}

export function dispatchNow(): number | undefined {
  return offset === undefined ? undefined : pageNow() + offset;
}

export function subscribeDispatchClock(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function resetDispatchClock(): void {
  offset = undefined;
}
