// Two things tell a tab that it needs a reload to receive updates, sooner than its build check,
// which runs when the window gains focus, at most once a minute: a newer server's event of a type
// this tab's build does not understand, and Dispatch closing the live socket because this tab's
// build is retired (`LIVE_SOCKET_BUILD_RETIRED_CLOSE`). The shell mounts before the event feed and
// the socket; they notify it directly, naming which, since only a retired build may reload a page
// by itself (`DeploymentResilience`).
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
