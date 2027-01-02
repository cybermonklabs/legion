import type {
  ArtifactBlock,
  BlockAttributeValue,
  IssueDetails,
  IssueSteps,
  StepTask,
} from "@legion/contracts";
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";

import { roleDocument } from "../../../api/issue-cache";
import { compareTimestamps } from "../../../lib/timestamps";
import { drawnLine, firstLineOf } from "../first-line";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { nodeWords, type TreeNode } from "../issue-tree";
import { neededIssues } from "../needed-issues";
import { PLAN_WORDS } from "../page-words";
import { type GanttRow, neededIds } from "./plan-order";

/**
 * Pure adapters for the chart's rows. Plan tasks get estimates from their plan blocks and
 * actual times from Legion's steps. Issue rows get estimates and starts from their caller.
 * Neither adapter reads a clock or makes a request; planChart owns every layout rule.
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

export interface GanttIssue {
  readonly blocked_by?: readonly string[] | null;
  readonly closed_at: string | null;
  readonly key: string;
  readonly needs?: readonly string[] | null;
  readonly title: string;
}

export interface IssueTimes {
  readonly estimate?: number;
  readonly start?: number;
}

export function issueRows(
  issues: readonly GanttIssue[],
  times: ReadonlyMap<string, IssueTimes>
): readonly GanttRow[] {
  return issues.map((issue) => {
    const held = times.get(issue.key);
    return {
      dependsOn: neededIssues(issue),
      ...(issue.closed_at === null ? {} : { end: Date.parse(issue.closed_at) }),
      ...(held?.estimate === undefined ? {} : { estimate: held.estimate }),
      key: issue.key,
      label: issue.title,
      ...(held?.start === undefined ? {} : { start: held.start }),
    };
  });
}

export interface PlanTaskReads {
  readonly issue: IssueDetails;
  /** The plan's blocks read (artifactBlocksQuery); undefined while out or refused. */
  readonly blocks: readonly ArtifactBlock[] | undefined;
  readonly steps: IssueSteps | undefined;
  /** The whole plan's tasks in writtenOrder, before the words filter. */
  readonly tasks: readonly TreeNode[];
}

export const DEFAULT_TASK = "default";

/** The earliest start of a task's records, where one has started. */
function startOf(task: StepTask): string | undefined {
  let earliest: string | undefined;
  for (const record of task.steps ?? []) {
    const started = record.started_at;
    if (started !== null && (earliest === undefined || compareTimestamps(started, earliest) < 0)) {
      earliest = started;
    }
  }
  return earliest;
}

/** The end of a stopped last record once another task started after it: the task's architect
 *  replaced it there. Null otherwise. */
function replacedAt(task: StepTask, read: readonly StepTask[]): string | null {
  const last = task.steps?.at(-1);
  const stopped = last?.result === "stopped" ? last.ended_at : null;
  if (stopped === null) return null;
  const replaced = read.some((other) => {
    const started = other.task === task.task ? undefined : startOf(other);
    return started !== undefined && compareTimestamps(started, stopped) > 0;
  });
  return replaced ? stopped : null;
}

/** The end of the task's newest passed merge, unless a step of the task started after it, which
 *  puts the task back at work. A retro, before or after the merge, changes neither; a failed,
 *  stopped or running merge is no end. Null where no merge ends the task. */
function mergedAt(task: StepTask): string | null {
  let merged: string | null = null;
  for (const record of task.steps ?? []) {
    const ended = record.ended_at;
    if (record.kind !== "merge" || record.result !== "passed" || ended === null) continue;
    if (merged === null || compareTimestamps(ended, merged) > 0) merged = ended;
  }
  if (merged === null) return null;
  const end = merged;
  const again = (task.steps ?? []).some(
    (record) =>
      record.kind === "step" &&
      record.started_at !== null &&
      compareTimestamps(record.started_at, end) > 0
  );
  return again ? null : end;
}

/**
 * The earliest record starts the task. Its merge (`mergedAt`) or a replacement (`replacedAt`)
 * ends it, and else the issue's close, once it has a record: one whose start never landed ends
 * there too, with no start. A step record's own end never ends it (spec R7): on an open issue,
 * with no merge and no replacement, it is open. Only a task with no record of its own never ran:
 * on a closed issue it carries the close instead.
 */
function actualTimes(
  task: StepTask,
  read: readonly StepTask[],
  closedAt: string | null
): Pick<GanttRow, "closed" | "end" | "start"> {
  const start = startOf(task);
  const recorded = (task.steps?.length ?? 0) > 0;
  const end = mergedAt(task) ?? replacedAt(task, read) ?? (recorded ? closedAt : null);
  return {
    ...(end === null && closedAt !== null ? { closed: Date.parse(closedAt) } : {}),
    ...(end === null ? {} : { end: Date.parse(end) }),
    ...(start === undefined ? {} : { start: Date.parse(start) }),
  };
}

/**
 * One row per plan task, then one per unmatched Legion task. Only a block of this issue's plan
 * document matches an estimate or a Legion task. While the issue runs the default plan, tasks
 * without their own Legion task plan from default's start and are marked ended once it ends. A
 * replaced default carries none: the issue then runs an owner's plan, so such a task has not
 * started and plans as any row with no start does. On a closed issue, a task that never ran -
 * neither it nor a default that carries it has a record - carries the close, once the steps read
 * has answered; while it stands refused, such a task is ended, with no time.
 * None of them gets an actual bar.
 */
export function planTaskRows({ issue, blocks, steps, tasks }: PlanTaskReads): readonly GanttRow[] {
  const read = (steps?.tasks ?? []).filter((task) => task.claim_plan == null);
  const plan = roleDocument(issue, "plan");
  const bySlug = artifactsBySlug(issue);
  const byBlock = new Map((blocks ?? []).map((block) => [block.id, block]));
  const timesOf = (one: StepTask) => actualTimes(one, read, issue.closed_at);
  const carrier = read.find((one) => one.task === DEFAULT_TASK && replacedAt(one, read) === null);
  const closed = issue.closed_at === null ? undefined : Date.parse(issue.closed_at);
  // With no default to carry them, the tasks carry what a default that never ran would: the
  // close. Only an answered steps read says that nothing ran; while it stands refused, a task of
  // a closed issue is ended, with no time.
  const carried: Pick<GanttRow, "closed" | "end" | "start"> =
    carrier !== undefined
      ? timesOf(carrier)
      : steps === undefined || closed === undefined
        ? {}
        : { closed };
  const notTasks = new Set(tasks.flatMap((task) => (task.type === "plan_task" ? [] : [task.id])));
  const matched = new Set<StepTask>();
  const rows = tasks.map((task): GanttRow => {
    const held = documentOfNode(task.id, bySlug);
    const block = task.type === "plan_task" && held?.artifact.id === plan?.id ? held : undefined;
    const legion = block === undefined ? undefined : read.find((one) => one.task === block.blockId);
    if (legion !== undefined) matched.add(legion);
    const estimate = estimateMinutes(
      block === undefined
        ? undefined
        : byBlock.get(block.blockId)?.attributes?.find((attribute) => attribute.name === "size")
            ?.value
    );
    const times =
      legion === undefined
        ? {
            ...(carried.start === undefined ? {} : { plansFrom: carried.start }),
            ...(carried.end !== undefined || (steps === undefined && closed !== undefined)
              ? { ended: true }
              : {}),
            ...(carried.closed === undefined ? {} : { closed: carried.closed }),
          }
        : timesOf(legion);
    return {
      dependsOn: neededIds(task).filter((id) => !notTasks.has(id)),
      ...(estimate === undefined ? {} : { estimate }),
      key: task.id,
      label: drawnLine(firstLineOf(nodeWords(task))),
      ...times,
    };
  });
  const legionRows = read.flatMap((one): GanttRow[] =>
    matched.has(one)
      ? []
      : [
          {
            dependsOn: [],
            key: one.task,
            label: one.task === DEFAULT_TASK ? PLAN_WORDS.legion_run : one.task,
            ...(one === carrier ? carried : timesOf(one)),
          },
        ]
  );
  const claimRows = (steps?.tasks ?? []).flatMap((task): GanttRow[] =>
    task.claim_plan == null
      ? []
      : [
          {
            dependsOn: (task.needs ?? []).map((need) => `claim/${need}`),
            key: `claim/${task.task}`,
            label: task.task,
          },
        ]
  );
  return [...rows, ...claimRows, ...legionRows];
}
