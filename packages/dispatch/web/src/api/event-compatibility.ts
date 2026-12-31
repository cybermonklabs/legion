export type ReloadReason = "unknown-event" | "build-retired" | "route-ended";

const listeners = new Set<(reason: ReloadReason) => void>();

export function requireEventReload(): void {
  for (const listener of listeners) listener("unknown-event");
}

export function requireBuildReload(): void {
  for (const listener of listeners) listener("build-retired");
}

export function noteEndedRoute(): void {
  for (const listener of listeners) listener("route-ended");
}

export function subscribeReload(listener: (reason: ReloadReason) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
