import type { CheckInReport } from "./check-in-report";

/**
 * Whether a check-in's pane has no head of its own: the thread's newest report has no form (or
 * no agent wrote yet) and the issue has no milestones, once they are read. Such a pane names the
 * next check-in and draws the thread as any thread; a report in the form's shape keeps its head.
 */
export function plainCheckIn(
  report: CheckInReport | undefined,
  milestones: readonly unknown[] | undefined
): boolean {
  return report?.fields === undefined && milestones !== undefined && milestones.length === 0;
}
