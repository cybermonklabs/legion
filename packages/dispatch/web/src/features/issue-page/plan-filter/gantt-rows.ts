import type { StepTask } from "@legion/contracts";

import { roleDocument } from "../../../api/issue-cache";
import type { IssueDetails, IssueSteps } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { drawnLine, firstLineOf } from "../first-line";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { nodeWords, type TreeNode } from "../issue-tree";
import { PLAN_WORDS } from "../page-words";
import type { GanttDependency, GanttRow } from "./plan-order";

/**
 * The Gantt chart's two adapters, which make its rows (`GanttRow`, `plan-order.ts`) from what the
 * page reads (dispatch://INFRA-5519 R1, R6): `planTaskRows` from the plan's tasks, the steps
 * Legion ran on the issue and the issues the tasks need, for the Plan view; and `issueRows` from
 * issue listing rows, whose start and estimate the caller gives, since an issue holds neither.
 *
 * Each adapter is a function of its input alone: it holds no React, makes no request and reads
 * no clock, so the chart's now and every rule of time stay `planChart`'s. What a row of each kind
 * draws, and why it draws no planned bar, is `planChart`'s too; the one mark made here is a task
 * of an issue under the issue, whose start is not known (`plansFrom: null`).
 */

/**
 * An issue as `issueRows` reads it: its key, its title, its close, the issues it is blocked by
 * (`null` where the read holds none) and, where the read carries it, the issues it merges after.
 * `IssueDetails` and `IssueSummary` of the generated API types fit it. `merge_after` is named here
 * alone, with the shape cybermonklabs/legion#6373's contract gives it (an optional list of keys,
 * `packages/contracts/src/dispatch-api-issues.ts` on its branch `INFRA-6597`), until the branch
 * holds #6373, and as the contract's member once it does.
 */
export interface GanttIssue {
  readonly blocked_by: readonly string[] | null;
  readonly closed_at: string | null;
  readonly key: string;
  readonly merge_after?: readonly string[];
  readonly title: string;
}

/** What the caller of `issueRows` holds of one issue's times: its actual start, in epoch
 *  milliseconds, and its estimate, in whole minutes, each where it holds one. */
export interface IssueTimes {
  readonly estimate?: number;
  readonly start?: number;
}

/** No issue's times: the Plan view holds none for the issues its tasks need. */
const NO_TIMES: ReadonlyMap<string, IssueTimes> = new Map();

/**
 * One row for each of `issues`, in their order: keyed by the issue's key and labelled by its
 * title, its close its actual end, its `blocked_by` keys dependencies of that kind and its
 * `merge_after` keys dependencies of the other, an issue read with no `merge_after` member giving
 * none, and its start and estimate those `times` gives its key, where it gives them.
 */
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

/** What `planTaskRows` makes the Plan view's rows from. */
export interface PlanTaskReads {
  /** The issue's read: its close, and which of its documents is its plan. */
  readonly issue: IssueDetails;
  /** The read of each issue a task needs, by its key, where that read has answered. */
  readonly issues: ReadonlyMap<string, GanttIssue>;
  /** The issue's steps read (`GET /api/v1/issues/{key}/steps`), or undefined while it is out or
   *  refused. */
  readonly steps: IssueSteps | undefined;
  /** The task nodes of Plan's whole view, with no words filter, in the order the view hands them
   *  over. */
  readonly tasks: readonly TreeNode[];
}

/** The one Legion task of an issue that runs the default plan (`plan.DefaultTask` in
 *  `packages/daemon/internal/plan`), whose row is Legion's run and carries the plan's tasks that
 *  Legion does not run on their own. */
const DEFAULT_TASK = "default";

/** The ids of the nodes `task` waits on, as the tree draws them: the tasks the Plan view's read
 *  says it waits on (`TreeNode.needs`, the read's `plan.needs`), each once. A node that is no plan
 *  task needs nothing. */
export function neededIds(task: TreeNode): readonly string[] {
  return task.type === "plan_task" ? (task.needs ?? []) : [];
}

/** The keys of the issues `task` waits on (`TreeNode.neededIssues`); a node that is no plan task
 *  needs none. */
export function neededIssueKeys(task: TreeNode): readonly string[] {
  return task.type === "plan_task" ? (task.neededIssues ?? []) : [];
}

/**
 * The actual times of the Legion task `task` of the steps read `read`, on an issue closed at
 * `closedAt` or open (Reading 3 of INFRA-5519's plan). Its start is the earliest start of its
 * records. Its end is the first of these: the end of its last record where that record is of kind
 * `merge`, has ended and passed; the end of its last record where that record stopped and another
 * Legion task of the read started after that end, since its architect replaced it (R6); the
 * issue's close; else none, also while it waits or is held. A failed, stopped or running merge
 * record ends nothing, and a record after a passed merge means the work goes on (Departure 8).
 */
function actualTimes(
  task: StepTask,
  read: readonly StepTask[],
  closedAt: string | null
): Pick<GanttRow, "end" | "start"> {
  const startOf = (one: StepTask): string | undefined => {
    let earliest: string | undefined;
    for (const record of one.steps ?? []) {
      const started = record.started_at;
      if (
        started !== null &&
        (earliest === undefined || compareTimestamps(started, earliest) < 0)
      ) {
        earliest = started;
      }
    }
    return earliest;
  };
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
 * The Plan view's rows (R6): one for each of `tasks`, then one for each issue they need, then one
 * for each Legion task of `steps` that names no plan task.
 *
 * A task's row is keyed by its node id and labelled by its first line. Its estimate is its size,
 * its place and cycle the read's, and it is blocked by each task and each issue it needs
 * (`TreeNode.needs`, `TreeNode.neededIssues`); a need of a node that is no plan task is none.
 * A task of an issue under the issue takes no actual times and its start is not known
 * (`plansFrom: null`): the steps read answers for this issue alone. An own task whose block of the
 * issue's plan document has the id of a Legion task takes that task's actual times (Readings 2 and
 * 3); a block of the same id in another document matches nothing. An own task Legion does not run
 * on its own is carried by Legion's run (Readings 4 and 5): it plans from the actual start of
 * `default`, where the read holds it, and is ended once `default` has an actual end or the issue
 * has closed.
 *
 * Each issue a task needs is one row through `issueRows`, from its read where `issues` holds it,
 * else keyed and labelled by its key, with no end. Each Legion task that names no plan task is a
 * row keyed by its id, with its actual times and no estimate, labelled Legion's run for `default`
 * and by its id otherwise.
 */
export function planTaskRows({ issue, issues, steps, tasks }: PlanTaskReads): readonly GanttRow[] {
  const read = steps?.tasks ?? [];
  const plan = roleDocument(issue, "plan");
  const bySlug = artifactsBySlug(issue);
  const timesOf = (one: StepTask) => actualTimes(one, read, issue.closed_at);
  const carrier = read.find((one) => one.task === DEFAULT_TASK);
  const carried = carrier === undefined ? {} : timesOf(carrier);
  const notTasks = new Set(tasks.flatMap((task) => (task.type === "plan_task" ? [] : [task.id])));
  const matched = new Set<StepTask>();
  const needed = new Set<string>();
  const rows = tasks.map((task): GanttRow => {
    const block =
      task.issue === undefined && plan !== undefined ? documentOfNode(task.id, bySlug) : undefined;
    const legion =
      block !== undefined && block.artifact.id === plan?.id
        ? read.find((one) => one.task === block.blockId)
        : undefined;
    if (legion !== undefined) matched.add(legion);
    const issueKeys = neededIssueKeys(task);
    for (const key of issueKeys) needed.add(key);
    let times: Pick<GanttRow, "end" | "ended" | "plansFrom" | "start">;
    if (task.issue !== undefined) times = { plansFrom: null };
    else if (legion !== undefined) times = timesOf(legion);
    else {
      times = {
        ...(carried.start === undefined ? {} : { plansFrom: carried.start }),
        ...(carried.end !== undefined || issue.closed_at !== null ? { ended: true } : {}),
      };
    }
    return {
      ...(task.cycle === undefined ? {} : { cycle: task.cycle }),
      dependsOn: [...neededIds(task).filter((id) => !notTasks.has(id)), ...issueKeys].map(
        (key): GanttDependency => ({ key, kind: "blocked_by" })
      ),
      ...(task.size === undefined ? {} : { estimate: task.size }),
      key: task.id,
      label: drawnLine(firstLineOf(nodeWords(task))),
      ...(task.position === undefined ? {} : { place: task.position }),
      ...times,
    };
  });
  const issueRowsOf = issueRows(
    [...needed].map(
      (key) => issues.get(key) ?? { blocked_by: null, closed_at: null, key, title: key }
    ),
    NO_TIMES
  );
  // A row for each Legion task that names no plan task. The row of `carrier`, an element of
  // `read` itself, takes the times already worked out for it (`carried`).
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
  return [...rows, ...issueRowsOf, ...legionRows];
}
