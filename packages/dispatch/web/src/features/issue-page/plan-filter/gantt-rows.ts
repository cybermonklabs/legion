import type { StepTask } from "@legion/contracts";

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
import { type GanttRow, neededId } from "./plan-order";

/**
 * Pure adapters for the chart's rows. Plan tasks get estimates from their plan blocks and
 * actual times from Legion's steps. Issue rows get estimates and starts from their caller.
 * Neither adapter reads a clock or makes a request; planChart owns every layout rule.
 */

/**
 * A `size` item's value as `main`'s encoder writes it, its total minutes followed by `m`
 * (`pmdoc/schema.go`'s `encodeTypedAttribute`), as whole minutes from 1 to 10,000, the bound of
 * INFRA-1253 R18. The server also stores 0 and more than 10,000, which give no estimate.
 */
export function estimateMinutes(
  value: BlockAttributeValue["value"] | undefined
): number | undefined {
  if (value === undefined) return undefined;
  const match = /^(\d+)m$/u.exec(value);
  if (match === null) return undefined;
  const minutes = Number(match[1]);
  return minutes >= 1 && minutes <= 10_000 ? minutes : undefined;
}

/** The one written form for estimates: 45m, 2h, 1h30m. */
export function estimateWords(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0 ? `${hours}h` : `${hours}h${rest}m`;
}

/** The issue fields this adapter reads: the key, the title, `closed_at` and `blocked_by`. Any
 *  other field of the issue read gives no dependency. */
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
