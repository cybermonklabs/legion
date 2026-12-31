export type ReloadReason = "unknown-event" | "build-retired";

const listeners = new Set<(reason: ReloadReason) => void>();

export function requireEventReload(): void {
  for (const listener of listeners) listener("unknown-event");
}

export function requireBuildReload(): void {
  for (const listener of listeners) listener("build-retired");
}

export function subscribeReload(listener: (reason: ReloadReason) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

const endedRouteListeners = new Set<() => void>();

export function noteEndedRoute(): void {
  for (const listener of endedRouteListeners) listener();
}

export function subscribeEndedRoute(listener: () => void): () => void {
  endedRouteListeners.add(listener);
  return () => {
    endedRouteListeners.delete(listener);
  };
}
