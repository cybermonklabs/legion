// A newer server can send event types this tab's build does not understand. The shell mounts
// before the event feed; notify it directly rather than waiting for its build check, which runs
// when the window gains focus, at most once a minute.
const listeners = new Set<() => void>();

export function requireEventReload(): void {
  for (const listener of listeners) listener();
}

export function subscribeEventReload(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
