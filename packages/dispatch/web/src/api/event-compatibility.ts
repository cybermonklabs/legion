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
