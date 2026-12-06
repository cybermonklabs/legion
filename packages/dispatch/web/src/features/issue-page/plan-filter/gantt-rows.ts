import type { StepTask } from "@legion/contracts";

import { roleDocument } from "../../../api/issue-cache";
import type { ArtifactBlock, IssueDetails, IssueSteps } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { drawnLine, firstLineOf } from "../first-line";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { nodeWords, type TreeNode } from "../issue-tree";
import { PLAN_WORDS } from "../page-words";
import { type GanttDependency, type GanttRow, neededId } from "./plan-order";

/**
 * Pure adapters for the chart's rows. Plan tasks get estimates from their plan blocks and
 * actual times from Legion's steps. Issue rows get estimates and starts from their caller.
 * Neither adapter reads a clock or makes a request; planChart owns every layout rule.
 */

/** Minutes and hours only, in whole minutes, bounded by INFRA-1253 R18. */
export function estimateMinutes(written: string | undefined): number | undefined {
  if (written === undefined) return undefined;
  const match = /^(?:(\d+)h(?:(\d+)m)?|(\d+)m)$/u.exec(written);
  if (match === null) return undefined;
  const minutes = Number(match[1] ?? 0) * 60 + Number(match[2] ?? match[3] ?? 0);
  return Number.isSafeInteger(minutes) && minutes > 0 && minutes <= 10_000 ? minutes : undefined;
}

/** The one written form for estimates: 45m, 2h, 1h30m. */
export function estimateWords(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0 ? `${hours}h` : `${hours}h${rest}m`;
}

/** The issue fields this adapter reads. merge_after stays local until #7362 merges. */
export interface GanttIssue {
  readonly blocked_by: readonly string[] | null;
  readonly closed_at: string | null;
  readonly key: string;
  readonly merge_after?: readonly string[];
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
      dependsOn: [
        ...(issue.blocked_by ?? []).map((key): GanttDependency => ({ key, kind: "blocked_by" })),
        ...(issue.merge_after ?? []).map((key): GanttDependency => ({ key, kind: "merge_after" })),
      ],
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

const DEFAULT_TASK = "default";

/**
 * Needs chips name tasks in the node's own document. A pin or the reference's spelling of its
 * document changes no target: block ids are unique within the document alone. Other chips
 * (citations and also-under, for example) give no dependency. Each target occurs once.
 */
export function neededIds(task: TreeNode): readonly string[] {
  return [
    ...new Set(
      task.chips.flatMap((chip) => {
        const id = neededId(task, chip);
        return id === undefined ? [] : [id];
      })
    ),
  ];
}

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

/**
 * The earliest record starts the task. Only a passed last merge, a stopped last record followed
 * by another task's start, or the issue's close ends it. A failed or running merge ends nothing,
 * and a record after a passed merge means the work goes on.
 */
function actualTimes(
  task: StepTask,
  read: readonly StepTask[],
  closedAt: string | null
): Pick<GanttRow, "end" | "start"> {
  const start = startOf(task);
  const last = task.steps?.at(-1);
  const stopped = last?.result === "stopped" ? last.ended_at : null;
  let end: string | null = null;
  if (last?.kind === "merge" && last.result === "passed") end = last.ended_at;
  if (end === null && stopped !== null) {
    const replaced = read.some((other) => {
      const started = other.task === task.task ? undefined : startOf(other);
      return started !== undefined && compareTimestamps(started, stopped) > 0;
    });
    if (replaced) end = stopped;
  }
  end ??= closedAt;
  return {
    ...(end === null ? {} : { end: Date.parse(end) }),
    ...(start === undefined ? {} : { start: Date.parse(start) }),
  };
}

/**
 * One row per plan task, then one per unmatched Legion task. Only a block of this issue's plan
 * document matches an estimate or a Legion task. Tasks without their own Legion task plan from
 * default's start and are marked ended once it ends or the issue closes. They get no actual bar.
 */
export function planTaskRows({ issue, blocks, steps, tasks }: PlanTaskReads): readonly GanttRow[] {
  const read = steps?.tasks ?? [];
  const plan = roleDocument(issue, "plan");
  const bySlug = artifactsBySlug(issue);
  const byBlock = new Map((blocks ?? []).map((block) => [block.id, block]));
  const timesOf = (one: StepTask) => actualTimes(one, read, issue.closed_at);
  const carrier = read.find((one) => one.task === DEFAULT_TASK);
  const carried = carrier === undefined ? {} : timesOf(carrier);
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
            ...(carried.end !== undefined || issue.closed_at !== null ? { ended: true } : {}),
          }
        : timesOf(legion);
    return {
      dependsOn: neededIds(task)
        .filter((id) => !notTasks.has(id))
        .map((key): GanttDependency => ({ key, kind: "blocked_by" })),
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
