import type { TimelineEstimateRatio, TimelineTask } from "@legion/contracts/dispatch-api-v2";

import { dayEnd, utcOf, type WallClock } from "../plan-filter/gantt-time";
import {
  DAY,
  expectedMinutes,
  type Finish,
  finishOf,
  hoursUsed,
  instant,
  isChild,
  isDone,
  type Span,
} from "./timeline-arithmetic";

export interface MilestoneIssueFacts {
  readonly closed_at: string | null;
  readonly status: string;
}

export interface MilestoneFacts {
  readonly done_at: string | null;
  readonly due_date: string | null;
  readonly issue_details?: readonly MilestoneIssueFacts[];
  readonly missing_tasks: readonly string[];
  readonly omitted_issues?: number;
  readonly tasks: readonly string[];
}

export type ShownState = "done" | "not_started" | "under_way";

export type MilestoneState =
  | { readonly kind: "done"; readonly at: number; readonly daysLate: number }
  | { readonly kind: "empty" }
  | { readonly from: "issues" | "tasks"; readonly kind: "finished" }
  | { readonly kind: "open"; readonly finish: Finish | undefined };

export interface MilestoneStanding {
  readonly done: number;
  readonly due: number | undefined;
  readonly expected: number;
  readonly found: readonly TimelineTask[];
  readonly missing: number;
  readonly state: MilestoneState;
  readonly unestimated: number;
  readonly unseen: number;
  readonly used: number;
}

function calendarDay(year: number, month: number, day: number): number {
  return utcOf(year, month, day, 0) / DAY;
}

export function daysLate(doneAt: number, dueDate: string | null, clock: WallClock): number {
  const match = dueDate === null ? null : /^(\d{4})-(\d{2})-(\d{2})$/u.exec(dueDate);
  if (match === null) return 0;
  const wall = clock.read(doneAt);
  const late =
    calendarDay(wall.year, wall.month, wall.day) -
    calendarDay(Number(match[1]), Number(match[2]), Number(match[3]));
  return Math.max(0, Math.round(late));
}

const AT_WORK: ReadonlySet<string> = new Set([
  "in_progress",
  "testing",
  "needs_review",
  "retro",
  "done",
]);

export function issuesShow(milestone: MilestoneFacts): ShownState | undefined {
  const members = milestone.issue_details ?? [];
  const hidden = milestone.omitted_issues ?? 0;
  if (members.length === 0 && hidden === 0) return undefined;
  if (hidden === 0 && members.every((member) => member.closed_at !== null)) return "done";
  return members.some((member) => member.closed_at !== null || AT_WORK.has(member.status))
    ? "under_way"
    : "not_started";
}

export function milestoneTaskId(task: TimelineTask): string {
  return task.claim?.task_id ?? task.key;
}

export function milestoneStanding(
  milestone: MilestoneFacts,
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  now: number,
  clock: WallClock,
  ratio?: TimelineEstimateRatio | null,
  leftOut = false
): MilestoneStanding {
  const named = new Set(milestone.tasks);
  const missing = new Set(milestone.missing_tasks.filter((key) => named.has(key)));
  const claimed = new Set(
    tasks.filter((task) => task.claim != null && !isChild(task)).map(milestoneTaskId)
  );
  const found = tasks.filter((task) => {
    const id = milestoneTaskId(task);
    return (
      !isChild(task) &&
      named.has(id) &&
      !missing.has(id) &&
      (task.claim != null || !claimed.has(id))
    );
  });
  const unseen = Math.max(0, named.size - missing.size - found.length);
  const due = milestone.due_date === null ? undefined : dayEnd(milestone.due_date, clock);
  const doneAt = instant(milestone.done_at);
  const done = found.filter(isDone).length;
  const state = ((): MilestoneState => {
    if (doneAt !== undefined) {
      return { at: doneAt, daysLate: daysLate(doneAt, milestone.due_date, clock), kind: "done" };
    }
    if (found.length === 0 && unseen === 0) {
      return issuesShow(milestone) === "done"
        ? { from: "issues", kind: "finished" }
        : { kind: "empty" };
    }
    if (unseen === 0 && done === found.length) return { from: "tasks", kind: "finished" };
    return {
      finish: unseen > 0 ? undefined : finishOf(tasks, planned, due, now, ratio, leftOut, found),
      kind: "open",
    };
  })();
  return {
    done,
    due,
    expected: found.reduce((sum, task) => sum + (expectedMinutes(task, ratio) ?? 0), 0),
    found,
    missing: missing.size,
    state,
    unestimated: found.filter((task) => task.estimate_minutes === null).length,
    unseen,
    used: found.reduce((sum, task) => sum + hoursUsed(task, now), 0),
  };
}
