/**
 * The press of the issue header's "Waiting on you · N" (plan PR 5 row 12; the design's Part 2,
 * 11.1 row 6) opens the issue's Dashboard with its list of what waits on the reader in view. The
 * press carries this as its navigation's state, and the Dashboard scrolls its list into view once
 * the list has drawn (`DashboardTab`). A module of its own, with no import, so the header, which
 * every tab draws, imports nothing of the Dashboard's lazily loaded chunk.
 */
export const WAITING_IN_VIEW = { waitingInView: true } as const;

/** Whether a navigation's `state` is the header's press for the list of what waits. */
export function asksWaitingInView(state: unknown): boolean {
  return (
    typeof state === "object" &&
    state !== null &&
    "waitingInView" in state &&
    state.waitingInView === true
  );
}
