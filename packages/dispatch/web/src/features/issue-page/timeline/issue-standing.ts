import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { dayEnd, type WallClock } from "../plan-filter/gantt-time";
import {
  type CourseLateness,
  type InboxAskStates,
  issueCourse,
  milestoneSteps,
} from "./issue-course";
import type { MilestoneAsk } from "./milestone-asks";
import { type OwnerFinish, ownerFinish } from "./milestone-owner-dates";
import {
  countedRuns,
  type Finish,
  forecasts,
  instant,
  isChild,
  issueFinish,
  type NoFinish,
  timelineTasks,
} from "./timeline-arithmetic";
import { milestoneItems } from "./timeline-milestone-rows";

/**
 * Whether an open issue's Finish line says "Late": once its due day has passed. Before then a
 * finish after the due day is red (`OwnerFinish.late`) without the word. A chart that finishes by
 * its milestones' owners' dates (`byOwners`, a pane's) says it only while a milestone is still to
 * deliver.
 */
export function chartSaysLate(
  ending: Finish | NoFinish | undefined,
  due: number | undefined,
  now: number,
  byOwners: boolean
): boolean {
  if (byOwners && ownerFinish(ending) === undefined) return false;
  return due !== undefined && now >= due;
}

/** How a check-in's issue stands: its row's chips and the facts at the head of its pane. */
export interface IssueStanding {
  /** The first open ask asked of the reader that a milestone not done waits for
   *  (`issueCourse`). */
  readonly waitingOnYou: MilestoneAsk | undefined;
  /** A milestone not done is marked blocked by its owner (`issueCourse`). */
  readonly blocked: boolean;
  /** The Late or Likely late chip: how late the milestones not done are (`issueCourse`). */
  readonly lateness: CourseLateness | undefined;
  /** The Finish line's Late: the issue's due day has passed while it is still to deliver
   *  (`chartSaysLate`). A milestone's Late chip can stand while this is false. */
  readonly dueLate: boolean;
  /** The chart's finish: by the milestones' owners' dates where the issue has milestones
   *  (`ownerFinish`), else the forecast of its tasks (`issueFinish`). None while it gives no date. */
  readonly finish: OwnerFinish | undefined;
  readonly due: number | undefined;
  /** The milestones done of all of them, or, with no milestones, the issue's own tasks. */
  readonly done: { readonly done: number; readonly of: number } | undefined;
  /** The first milestone not done, by its owner's date (`issueCourse`), with that date. */
  readonly next: { readonly at: number | undefined; readonly name: string } | undefined;
}

const CLOSED: IssueStanding = {
  blocked: false,
  done: undefined,
  due: undefined,
  dueLate: false,
  finish: undefined,
  lateness: undefined,
  waitingOnYou: undefined,
  next: undefined,
};

/**
 * How an issue stands at the head of its check-in's pane. What is next, when, whether it is late
 * and whether it waits on the reader come from its milestones alone (`issueCourse`), as its row's
 * chips do; the finish and the Finish line's Late come from its chart (`chartSaysLate`), by its
 * milestones' owners' dates where it has milestones. A closed issue is none of these.
 */
export function issueStanding(
  read: IssueTimeline,
  milestones: readonly MilestoneRead[],
  now: number,
  clock: WallClock,
  reader: string | undefined,
  inbox: InboxAskStates
): IssueStanding {
  if (instant(read.closed_at) !== undefined) return CLOSED;
  const ratio = read.estimate_ratio ?? null;
  const all = timelineTasks(read);
  const counted = countedRuns(read, all);
  const planned = forecasts(counted.tasks, now, ratio);
  const due = read.due_date === null ? undefined : dayEnd(read.due_date, clock);
  const own = all.filter((task) => !isChild(task));
  const items = milestoneItems(
    milestones,
    counted.tasks,
    own,
    planned,
    now,
    clock,
    ratio,
    counted.leftOut
  );
  const ending = issueFinish(
    read,
    counted,
    planned,
    due,
    now,
    ratio,
    items.map((item) => ({ done: item.sign.kind === "done", expectedAt: item.estimate?.at }))
  );
  const byOwners = items.length > 0;
  const course = issueCourse(milestoneSteps(milestones, clock), now, reader, inbox);
  return {
    blocked: course.blocked,
    done: byOwners
      ? { done: items.filter((item) => item.sign.kind === "done").length, of: items.length }
      : own.length === 0
        ? undefined
        : { done: own.filter((task) => task.done).length, of: own.length },
    due,
    dueLate: chartSaysLate(ending, due, now, byOwners),
    finish: byOwners ? ownerFinish(ending) : forecastFinish(ending),
    lateness: course.lateness,
    waitingOnYou: course.waitingOnYou,
    next: course.next,
  };
}

/** The finish of an issue without milestones, in a pane's form: the forecast's date, or none. */
function forecastFinish(ending: Finish | NoFinish | undefined): OwnerFinish | undefined {
  if (ending === undefined) return undefined;
  return "reason" in ending
    ? { kind: "none", undated: 0 }
    : { at: ending.at, kind: "at", late: ending.lateness === "late" };
}
