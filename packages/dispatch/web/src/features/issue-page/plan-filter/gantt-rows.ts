import type { StepTask } from "@legion/contracts";
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";

import { roleDocument } from "../../../api/issue-cache";
import type {
  ArtifactBlock,
  BlockAttributeValue,
  IssueDetails,
  IssueSteps,
} from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { drawnLine, firstLineOf } from "../first-line";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { nodeWords, type TreeNode } from "../issue-tree";
import { PLAN_WORDS } from "../page-words";
import { type GanttRow, neededIds } from "./plan-order";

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

export function estimateWords(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0 ? `${hours}h` : `${hours}h${rest}m`;
}

export interface GanttIssue {
  readonly blocked_by: readonly string[] | null;
  readonly closed_at: string | null;
  readonly key: string;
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
      dependsOn: issue.blocked_by ?? [],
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
  readonly blocks: readonly ArtifactBlock[] | undefined;
  readonly steps: IssueSteps | undefined;
  readonly tasks: readonly TreeNode[];
}

export const DEFAULT_TASK = "default";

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

export function planTaskRows({ issue, blocks, steps, tasks }: PlanTaskReads): readonly GanttRow[] {
  const read = steps?.tasks ?? [];
  const plan = roleDocument(issue, "plan");
  const bySlug = artifactsBySlug(issue);
  const byBlock = new Map((blocks ?? []).map((block) => [block.id, block]));
  const timesOf = (one: StepTask) => actualTimes(one, read, issue.closed_at);
  const carrier = read.find((one) => one.task === DEFAULT_TASK && replacedAt(one, read) === null);
  const closed = issue.closed_at === null ? undefined : Date.parse(issue.closed_at);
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
  return [...rows, ...legionRows];
}
