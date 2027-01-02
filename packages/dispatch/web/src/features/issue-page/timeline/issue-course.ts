import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { dayEnd, type WallClock } from "../plan-filter/gantt-time";
import { type MilestoneAsk, waitedAsks } from "./milestone-asks";
import { instant } from "./timeline-arithmetic";

/**
 * One dated step of an issue's course, as its owner set it. Today an issue's steps are its
 * milestones (`milestoneSteps`); plan tasks with a day can be a second source.
 */
export interface CourseStep {
  /** The asks the step waits for. */
  readonly asks: readonly MilestoneAsk[];
  /** Its owner marked it blocked. */
  readonly blocked: boolean;
  /** The end of its due day, in ms; none without a due day. */
  readonly due: number | undefined;
  readonly done: boolean;
  /** When its owner expects it, in ms; none without a date. */
  readonly expected: number | undefined;
  readonly name: string;
}

/** How late a step not done is: "late" once its due day is over, or, with no due day, once its
 *  owner's date has passed; "likely_late" before that, while its owner's date is on or after the
 *  due day. */
export type CourseLateness = "late" | "likely_late";

/** What is next for an issue and when, and whether it is late, waits on the reader or is blocked. */
export interface IssueCourse {
  /** A step not done is marked blocked by its owner. */
  readonly blocked: boolean;
  /** The latest of the steps not done (`CourseLateness`): "late" where one is late, else
   *  "likely_late" where one is likely late; none where no step is either. */
  readonly lateness: CourseLateness | undefined;
  /** The first open ask asked of the reader that a step not done waits for. */
  readonly waitingOnYou: MilestoneAsk | undefined;
  /** The first step not done, by its owner's date, those with no date last. */
  readonly next: { readonly at: number | undefined; readonly name: string } | undefined;
}

/** The states of the asks the Inbox holds, by their ids. */
export type InboxAskStates = ReadonlyMap<string, string>;

/** An issue's milestones as steps of its course, in their order; done once marked done, blocked
 *  while its owner's status says so (`status`). */
export function milestoneSteps(
  milestones: readonly MilestoneRead[],
  clock: WallClock
): readonly CourseStep[] {
  return [...milestones]
    .sort((one, other) => one.order - other.order)
    .map((milestone) => ({
      asks: waitedAsks(milestone),
      blocked: milestone.status === "blocked",
      due: milestone.due_date === null ? undefined : dayEnd(milestone.due_date, clock),
      done: milestone.done_at !== null,
      expected: instant(milestone.expected_at),
      name: milestone.name,
    }));
}

export function stepLateness(
  step: Pick<CourseStep, "due" | "expected">,
  now: number
): CourseLateness | undefined {
  if (step.due === undefined) {
    return step.expected !== undefined && step.expected <= now ? "late" : undefined;
  }
  if (now >= step.due) return "late";
  return step.expected !== undefined && step.expected >= step.due ? "likely_late" : undefined;
}

/**
 * An issue's course from its steps. An ask waits on the reader by the Inbox's own data where the
 * Inbox holds it (`inbox`), else by the step's read of it: open and asked of the reader.
 */
export function issueCourse(
  steps: readonly CourseStep[],
  now: number,
  reader: string | undefined,
  inbox: InboxAskStates
): IssueCourse {
  const open = steps.filter((step) => !step.done);
  const next = open
    .map((step, index) => ({ index, step }))
    .sort((one, other) => {
      const first = one.step.expected ?? Infinity;
      const second = other.step.expected ?? Infinity;
      return first === second ? one.index - other.index : first < second ? -1 : 1;
    })
    .at(0)?.step;
  const lateness = open.map((step) => stepLateness(step, now));
  return {
    blocked: open.some((step) => step.blocked),
    lateness: lateness.includes("late")
      ? "late"
      : lateness.includes("likely_late")
        ? "likely_late"
        : undefined,
    waitingOnYou: open
      .flatMap((step) => step.asks)
      .find((ask) => {
        const held = inbox.get(ask.id);
        return held === undefined
          ? reader !== undefined && ask.state === "open" && ask.recipient === reader
          : held === "open";
      }),
    next: next === undefined ? undefined : { at: next.expected, name: next.name },
  };
}
