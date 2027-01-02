import type { MilestoneStanding } from "./milestone-standing";
import type { Finish, NoFinish } from "./timeline-arithmetic";
import type { MilestoneItem } from "./timeline-milestone-rows";

/** The words of a milestone's owner's date in the chart's compact form. */
export const MILESTONE_DATE_WORDS = {
  done: (day: string) => `done ${day}`,
  late: "late",
  moved: (day: string, was: string) => `${day}, was ${was}`,
  no_date: "no date",
  tasks_finished: "tasks finished",
} as const;

/** Whether a milestone is still to deliver: not marked done, and not every task of it finished. */
export function toDeliver(standing: MilestoneStanding): boolean {
  return standing.state.kind !== "done" && standing.state.kind !== "finished";
}

/**
 * The one short word at the end of a milestone's row in a pane: "done Jan 1" once it is marked
 * done; "late" once its due day has passed; the owner's date ("Jan 3"), with the date it moved
 * from ("Jan 5, was Jan 3"); else "no date". It is red once the due day has passed, when the date
 * is after the due day, and when the date has passed.
 */
export function compactMilestoneWords(
  item: Pick<MilestoneItem, "estimate" | "standing">,
  now: number,
  day: (at: number) => string
): { readonly red: boolean; readonly words: string } {
  const { estimate: owner, standing } = item;
  const state = standing.state;
  if (state.kind === "done") return { red: false, words: MILESTONE_DATE_WORDS.done(day(state.at)) };
  if (standing.due !== undefined && standing.due <= now) {
    return { red: true, words: MILESTONE_DATE_WORDS.late };
  }
  if (state.kind === "finished") return { red: false, words: MILESTONE_DATE_WORDS.tasks_finished };
  if (owner === undefined) return { red: false, words: MILESTONE_DATE_WORDS.no_date };
  const shown = day(owner.at);
  const was = owner.firstAt === undefined ? shown : day(owner.firstAt);
  return {
    red: owner.at <= now || (standing.due !== undefined && owner.at >= standing.due),
    words: was === shown ? shown : MILESTONE_DATE_WORDS.moved(shown, was),
  };
}

/** The issue's finish in a pane by its owners' dates: the latest of them, late when it is after
 *  the issue's due day, or none while a milestone still to deliver has no date. */
export type OwnerFinish =
  | { readonly at: number; readonly kind: "at"; readonly late: boolean }
  | { readonly kind: "none"; readonly undated: number };

/** The issue's finish (`issueFinish`) where its milestones' owners' dates give it
 *  (`OwnerFinish`); undefined where they do not: no milestone is still to deliver, or the issue is
 *  closed. */
export function ownerFinish(ending: Finish | NoFinish | undefined): OwnerFinish | undefined {
  if (ending === undefined) return undefined;
  if ("reason" in ending) {
    return ending.reason === "milestone" ? { kind: "none", undated: ending.count } : undefined;
  }
  return ending.milestones === true
    ? { at: ending.at, kind: "at", late: ending.lateness === "late" }
    : undefined;
}
