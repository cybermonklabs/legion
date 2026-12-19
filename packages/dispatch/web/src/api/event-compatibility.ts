// What tells a tab that a newer build of Dispatch serves it, sooner than its build check, which
// runs when the window gains focus, at most once a minute:
//   - `unknown-event`: a newer server's event of a type this tab's build does not understand;
//   - `newer-build`: Dispatch saying, once every live process serves one build, that it is not this
//     tab's (`update_available` on the live socket, and the build check on focus);
//   - `build-retired`: Dispatch retiring this tab's build: its live socket closed with
//     `LIVE_SOCKET_BUILD_RETIRED_CLOSE`, or a request answered `410 BUILD_RETIRED`;
//   - `press-retired`: a write the reader pressed answered `410 BUILD_RETIRED`, which the write store
//     says once it has kept that write, so the reload it asks for sends the write again.
// The shell and the router mount before the event feed, the socket and the write store; those
// notify them directly, naming which. What each reason says is written once, below
// (`REASON_FACTS`): only a retired build may reload a page by itself, and a visible one only for the
// reader's own press (`DeploymentResilience`); and only a build every live process serves turns
// the next navigation into a full load (`DeploymentRouter`).
export type ReloadReason = "unknown-event" | "newer-build" | "build-retired" | "press-retired";

/** What each reason says: whether Dispatch retired this tab's build (`retires`), and whether the
 *  build every live process serves is known to be another (`namesServedBuild`); an event this
 *  build cannot read says only that some newer build exists, which during a roll may not be the
 *  one a load lands on. A reason added to the union fails the typecheck until it has a row. */
const REASON_FACTS = {
  "unknown-event": { namesServedBuild: false, retires: false },
  "newer-build": { namesServedBuild: true, retires: false },
  "build-retired": { namesServedBuild: true, retires: true },
  "press-retired": { namesServedBuild: true, retires: true },
} as const satisfies Record<ReloadReason, { namesServedBuild: boolean; retires: boolean }>;

/** Whether `reason` says Dispatch retired this tab's build, by a request or a refused press. */
export function isRetirement(reason: ReloadReason): boolean {
  return REASON_FACTS[reason].retires;
}

/** Whether `reason` says the build every live process serves is another than this tab's. */
export function namesServedBuild(reason: ReloadReason): boolean {
  return REASON_FACTS[reason].namesServedBuild;
}

const listeners = new Set<(reason: ReloadReason) => void>();

function notify(reason: ReloadReason): void {
  for (const listener of listeners) listener(reason);
}

export function requireEventReload(): void {
  notify("unknown-event");
}

export function requireNewerBuild(): void {
  notify("newer-build");
}

export function requireBuildReload(): void {
  notify("build-retired");
}

export function requirePressReload(): void {
  notify("press-retired");
}

export function subscribeReload(listener: (reason: ReloadReason) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
