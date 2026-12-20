// What a pane's activity reports say of its phase reminder's wake, read one way by each real-binary
// suite of this package that asserts it (`extensions/legion-phase-stall-omp.test.ts` and
// `extensions/legion-model-fallback-omp.test.ts`). Nothing here starts a pane.
import { LegionActivityRequest } from "@legion/contracts/legion-api";
import type { LegionPaneProgress } from "@legion/pi-shared/test/omp-harness";

/** `POST /legion/v1/claims/activity`, the session's own report of what it is doing
 * (packages/pi-shared/src/session-activity.ts), whose `phase.nextReminderAt` is the phase
 * reminder's wake (`phaseWake` in pi-shared's phase-reminder.ts). The plugin sends it at each turn
 * end it settles and whenever the report's content changes, so how many a case sees between two
 * turns is the host's timing. What those reports hold is asserted in
 * extensions/legion-session-activity-omp.test.ts. */
export const ACTIVITY_ROUTE = "/legion/v1/claims/activity";

/**
 * What each activity report the pane sent after its `turn`th turn's model request says of the
 * reminder wake, in order: how far ahead of itself the report put the wake it named, in ms (its
 * `phase.nextReminderAt` less its own `at`, both on the pane's clock), or null for a report that
 * names no live wake. A pane that served no `turn`th turn answers `[]`.
 *
 * Where `before` is given, only the reports sent before the pane's `before`th turn's model request
 * count, and a pane that served no such turn throws, naming it: a bound past the pane's turns would
 * read every later report as inside it.
 */
export function wakeReportsAfter(
  pane: Pick<LegionPaneProgress, "requests" | "turns">,
  turn: number,
  before?: number
): (number | null)[] {
  const turns = pane.turns();
  const request = turns[turn - 1];
  const from = request === undefined ? -1 : pane.requests.indexOf(request);
  if (from < 0) return [];
  let to = pane.requests.length;
  if (before !== undefined) {
    const bound = turns[before - 1];
    if (bound === undefined) {
      throw new Error(`the pane served no turn ${before}, the bound of its wake reports`);
    }
    to = pane.requests.indexOf(bound);
  }
  return pane.requests.slice(from + 1, to).flatMap((later) => {
    if (later.path !== ACTIVITY_ROUTE) return [];
    const { at, phase } = LegionActivityRequest.parse(later.body).activity;
    return [
      phase.nextReminderAt === null ? null : Date.parse(phase.nextReminderAt) - Date.parse(at),
    ];
  });
}
