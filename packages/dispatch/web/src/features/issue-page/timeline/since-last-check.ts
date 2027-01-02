import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { changedAfter, instant, isChild, timelineTasks } from "./timeline-arithmetic";

/** What finished in an issue at or after a person's last look (`cut`), read from the records the
 *  timeline holds: the issue's own tasks done, its milestones done, the pull requests of its
 *  outputs merged and its child issues closed, each by its name, in the order it finished. An
 *  instant counts by the timeline's own rule for "changed since" (`changedAfter`). */
export interface FinishedSince {
  readonly children: readonly string[];
  readonly milestones: readonly string[];
  readonly pulls: readonly string[];
  readonly tasks: readonly string[];
}

function since(at: string | null, cut: number): boolean {
  const when = instant(at);
  return when !== undefined && changedAfter([when], cut);
}

function inOrder<T>(rows: readonly T[], at: (row: T) => string | null, name: (row: T) => string) {
  return rows
    .map((row) => ({ at: instant(at(row)) ?? 0, name: name(row) }))
    .sort((one, other) => one.at - other.at)
    .map((row) => row.name);
}

export function finishedSince(
  read: IssueTimeline,
  milestones: readonly MilestoneRead[],
  cut: number
): FinishedSince {
  return {
    children: inOrder(
      read.child_issues.filter((child) => since(child.closed_at, cut)),
      (child) => child.closed_at,
      (child) => child.title
    ),
    milestones: inOrder(
      milestones.filter((milestone) => since(milestone.done_at, cut)),
      (milestone) => milestone.done_at,
      (milestone) => milestone.name
    ),
    pulls: inOrder(
      read.outputs.flatMap((output) =>
        output.kind === "pull_request" && output.state === "merged" && since(output.merged_at, cut)
          ? [output]
          : []
      ),
      (output) => output.merged_at,
      (output) => output.title
    ),
    tasks: inOrder(
      timelineTasks(read).filter((task) => !isChild(task) && task.done && since(task.done_at, cut)),
      (task) => task.done_at,
      (task) => task.label
    ),
  };
}

/** The words of the reader's last look on the chart. */
export const CHECKED_WORDS = {
  line: (ago: string) => `You last read this ${ago}`,
} as const;

function counted(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

/** What finished since the last look, counted ("2 milestones, 6 pull requests merged"); empty when
 *  nothing finished. */
export function finishedCounts(finished: FinishedSince): string {
  return [
    ...(finished.milestones.length === 0
      ? []
      : [counted(finished.milestones.length, "milestone", "milestones")]),
    ...(finished.tasks.length === 0 ? [] : [counted(finished.tasks.length, "task", "tasks")]),
    ...(finished.children.length === 0
      ? []
      : [counted(finished.children.length, "child issue", "child issues")]),
    ...(finished.pulls.length === 0
      ? []
      : [`${counted(finished.pulls.length, "pull request", "pull requests")} merged`]),
  ].join(", ");
}
