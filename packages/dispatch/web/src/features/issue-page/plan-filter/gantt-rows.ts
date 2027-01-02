import type { ArtifactBlock, BlockAttributeValue, IssueDetails } from "@legion/contracts";
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";
import type { TimelineChildIssue, TimelineTask } from "@legion/contracts/dispatch-api-v2";

import { roleDocument } from "../../../api/issue-cache";
import { drawnLine, firstLineOf } from "../first-line";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import type { TreeNode } from "../issue-tree";
import { childRuns } from "../timeline/timeline-arithmetic";
import { nodeWords } from "../tree-words";
import type { GanttAxis } from "./gantt-time";
import { type GanttRow, neededIds } from "./plan-order";

/**
 * Pure adapters for the chart's rows. Plan tasks get estimates from their plan blocks, for the
 * task list's order. The timeline draws a task of the issue and an issue under it as one kind of
 * row: an issue under it stands as a task of its own (`childTask`), with that issue's runs.
 * Neither adapter reads a clock or makes a request.
 */

/**
 * A `size` item's value as the blocks read gives a `minutes` item, a JSON number of minutes
 * (`model.BlockAttributeValue`'s MarshalJSON), as whole minutes from 1 to `MINUTES_ATTRIBUTE_MAX`
 * (10,000), the bound of a written estimate. The server also stores 0 and more than 10,000, up to
 * the largest safe integer, which give no estimate, and so does any value that is not a number.
 */
export function estimateMinutes(
  value: BlockAttributeValue["value"] | undefined
): number | undefined {
  return typeof value === "number" &&
    Number.isInteger(value) &&
    value >= 1 &&
    value <= MINUTES_ATTRIBUTE_MAX
    ? value
    : undefined;
}

/** The one written form for estimates: 45m, 2h, 1h30m. */
export function estimateWords(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0 ? `${hours}h` : `${hours}h${rest}m`;
}

export interface PlanTaskReads {
  readonly issue: IssueDetails;
  /** The plan's blocks read (artifactBlocksQuery); undefined while out or refused. */
  readonly blocks: readonly ArtifactBlock[] | undefined;
  /** The whole plan's tasks in writtenOrder, before the words filter. */
  readonly tasks: readonly TreeNode[];
}

/** One row per task of the plan, in the order handed over, with the estimate of a block of
 *  this issue's plan document and the tasks it needs. */
export function planTaskRows({ issue, blocks, tasks }: PlanTaskReads): readonly GanttRow[] {
  const plan = roleDocument(issue, "plan");
  const bySlug = artifactsBySlug(issue);
  const byBlock = new Map((blocks ?? []).map((block) => [block.id, block]));
  const notTasks = new Set(tasks.flatMap((task) => (task.type === "plan_task" ? [] : [task.id])));
  return tasks.map((task): GanttRow => {
    const held = documentOfNode(task.id, bySlug);
    const block = task.type === "plan_task" && held?.artifact.id === plan?.id ? held : undefined;
    const estimate = estimateMinutes(
      block === undefined
        ? undefined
        : byBlock.get(block.blockId)?.attributes?.find((attribute) => attribute.name === "size")
            ?.value
    );
    return {
      dependsOn: neededIds(task).filter((id) => !notTasks.has(id)),
      ...(estimate === undefined ? {} : { estimate }),
      key: task.id,
      label: drawnLine(firstLineOf(nodeWords(task))),
    };
  });
}

export function childTaskKey(key: string): string {
  return `#${key}`;
}

export function childTask(child: TimelineChildIssue, tasks: readonly TimelineTask[]): TimelineTask {
  const own = tasks.filter((task) => task.issue_key === child.key);
  // With tasks left out of the read, their sum is not the child's estimate.
  const estimates =
    own.length < child.tasks ? [] : own.flatMap((task) => task.estimate_minutes ?? []);
  const runs = childRuns(child, own);
  const done = child.status === "done" || child.closed_at !== null;
  return {
    done,
    done_at: child.closed_at,
    estimate_minutes: estimates.length === 0 ? null : estimates.reduce((sum, one) => sum + one, 0),
    in_plan: true,
    key: childTaskKey(child.key),
    label: child.title,
    large_pull_request: null,
    needs: [],
    outputs: own.flatMap((task) => task.outputs),
    runs: [...runs],
    sent_back: 0,
    slow_first_run_hours: null,
    under_way: !done && own.some((task) => task.under_way),
  };
}

/** One shape on the time axis. */
export interface GanttSpan {
  readonly from: number;
  readonly to: number;
}

/** One row as the chart draws it: its row, and the time still expected of it, which is late
 *  where it makes the issue late. */
export interface GanttBars {
  readonly kind: "row";
  readonly row: GanttRow;
  readonly late?: boolean;
  readonly planned?: GanttSpan;
  /** A heading between rows: its label only, with no track, and on a phone no card. */
  readonly heading?: boolean;
  /** A row over a group of rows, drawn on a band; `open` where its rows follow it. */
  readonly summary?: "closed" | "open";
  /** A row of an open group, a step in under the group's row, and on a phone in its card. */
  readonly member?: "inside" | "last";
}

/** An arrow from the end of the row depended on to the start of the dependent. One the chart
 *  draws at rest is `rest`; the rest it draws only into the row the reader points at or stands
 *  on. */
export interface GanttArrow {
  readonly from: string;
  readonly fromAt: number;
  readonly rest: boolean;
  readonly to: string;
  readonly toAt: number;
}

export interface GanttLayout {
  readonly arrows: readonly GanttArrow[];
  readonly axis: GanttAxis;
  /** The reader's last look, drawn as a line of round dots with its words (`CheckedMark`). */
  readonly checked?: { readonly at: number; readonly words: string };
  readonly due?: number;
  readonly finish?: { readonly at: number; readonly late: boolean; readonly words: string };
  readonly now: number;
  readonly rows: readonly GanttBars[];
}
