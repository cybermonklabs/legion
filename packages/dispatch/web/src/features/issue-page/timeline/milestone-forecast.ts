import type { IssueTimeline, MilestoneRead, TimelineTask } from "@legion/contracts/dispatch-api-v2";
import {
  type QueryClient,
  type QueryFunctionContext,
  useQueries,
  useQueryClient,
} from "@tanstack/react-query";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { dayEnd, MINUTE, wallClock, type WallClock } from "../plan-filter/gantt-time";
import {
  countedRuns,
  finishOf,
  forecasts,
  instant,
  isChild,
  isDone,
  timelineTasks,
} from "./timeline-arithmetic";

export type MilestoneForecast =
  | { readonly at: number; readonly late: boolean }
  | { readonly missing: string };

interface ForecastReads {
  readonly timeline: (issue: string) => IssueTimeline | null | undefined;
  readonly milestones: (issue: string) => readonly MilestoneRead[] | null | undefined;
}

interface ClaimStep {
  readonly started_at: string | null;
  readonly ended_at: string | null;
  readonly state: "not started" | "running" | "done" | "dropped";
}

// Claim steps are optional on servers that only know Legion's execution records.
interface ForecastTask extends TimelineTask {
  readonly claim?: {
    readonly task_id?: string;
    readonly state: "not_started" | "under_way" | "done" | "dropped";
    readonly steps: readonly ClaimStep[];
  };
}

interface WaitedMilestone {
  readonly ref: string;
  readonly issue_closed_at: string | null;
  readonly issue_status: string | null;
  readonly done_at: string | null;
  readonly missing: boolean;
}

type ForecastWaits = MilestoneRead["waits_for"] & {
  readonly milestone_details?: readonly WaitedMilestone[];
  readonly omitted_milestones?: number;
};

type ForecastPart =
  | { readonly at: number; readonly earliest: number | undefined }
  | { readonly missing: string }
  | "pending"
  | undefined;

const MIN_MEASURED_STEPS = 3;
const MAX_FORECAST_READS = 4;

function measuredDuration(step: ClaimStep): number | undefined {
  if (step.state !== "done") return undefined;
  const start = instant(step.started_at);
  const end = instant(step.ended_at);
  return start !== undefined && end !== undefined && start <= end ? end - start : undefined;
}

function remainingStep(step: ClaimStep, median: number, now: number): number {
  if (step.state === "done" || step.state === "dropped") return 0;
  const start = step.state === "running" ? instant(step.started_at) : undefined;
  const elapsed = start === undefined ? 0 : Math.max(now - start, 0);
  return Math.max(median - elapsed, 0);
}

function claimWork(
  tasks: readonly ForecastTask[],
  targets: readonly ForecastTask[],
  now: number
): ForecastPart {
  if (targets.length === 0) return undefined;
  const measured = tasks
    .flatMap((task) => task.claim?.steps.flatMap((step) => measuredDuration(step) ?? []) ?? [])
    .sort((left, right) => left - right);
  if (measured.length < MIN_MEASURED_STEPS) {
    return { missing: `${measured.length} of ${MIN_MEASURED_STEPS} steps finished so far` };
  }
  const middle = Math.floor(measured.length / 2);
  const right = measured[middle] as number;
  const median = measured.length % 2 === 0 ? ((measured[middle - 1] ?? right) + right) / 2 : right;
  const claimTasks = tasks
    .filter((task) => task.claim !== undefined)
    .map((task) => ({
      ...task,
      done: claimDone(task),
      estimate_minutes:
        (task.claim?.steps.reduce((sum, step) => sum + remainingStep(step, median, now), 0) ?? 0) /
        MINUTE,
      runs: [],
    }));
  const planned = forecasts(claimTasks, now);
  const ends = targets.map((task) => planned.get(task.key)?.to);
  if (ends.some((end) => end === undefined)) return { missing: "claim steps cannot be ordered" };
  const at = Math.max(...ends.flatMap((end) => end ?? []));
  return { at, earliest: at };
}

function claimDone(task: ForecastTask): boolean {
  return task.claim?.state === "done" || task.claim?.state === "dropped" || isDone(task);
}

function latestPart(parts: readonly ForecastPart[]): ForecastPart {
  let at: number | undefined;
  let earliest = Number.NEGATIVE_INFINITY;
  let uncertain = false;
  for (const part of parts) {
    if (part === undefined) continue;
    if (part === "pending" || "missing" in part) return part;
    at = Math.max(at ?? part.at, part.at);
    if (part.earliest === undefined) uncertain = true;
    else earliest = Math.max(earliest, part.earliest);
  }
  return at === undefined ? undefined : { at, earliest: uncertain ? undefined : earliest };
}

function workOf(read: IssueTimeline, now: number, named?: readonly string[]): ForecastPart {
  if (read.closed_at !== null) return undefined;
  const tasks: readonly ForecastTask[] = timelineTasks(read);
  const own = tasks.filter((task) => !isChild(task) && task.in_plan);
  if (named === undefined && (read.omitted_tasks > 0 || read.omitted_child_issues > 0)) {
    return {
      missing: `${read.issue_key} has ${read.omitted_tasks + read.omitted_child_issues} tasks or child issues left out`,
    };
  }
  const targets =
    named === undefined
      ? own
      : own.filter(
          (task) => named.includes(task.key) || named.includes(task.claim?.task_id ?? task.key)
        );
  if (named !== undefined && targets.length < new Set(named).size) {
    return { missing: `${read.issue_key} does not show every task on the milestone` };
  }
  const open = targets.filter((task) => !claimDone(task));
  if (open.length === 0) {
    if (named !== undefined) return undefined;
    return { missing: `${read.issue_key} has no ${own.length > 0 ? "open steps" : "steps yet"}` };
  }
  const claim = claimWork(
    own,
    open.filter((task) => task.claim !== undefined),
    now
  );
  const native = open.filter((task) => task.claim === undefined);
  if (native.length === 0) return claim;
  const counted = countedRuns(
    read,
    tasks.filter((task) => task.claim === undefined)
  );
  const planned = forecasts(counted.tasks, now, read.estimate_ratio);
  if (native.some((task) => !planned.has(task.key)))
    return { missing: `${read.issue_key} has unfinished tasks without a forecast` };
  const finish = finishOf(
    counted.tasks,
    planned,
    undefined,
    now,
    read.estimate_ratio,
    counted.leftOut,
    native
  );
  return latestPart([
    claim,
    finish === undefined
      ? { missing: `${read.issue_key} has unfinished tasks without a forecast` }
      : { at: finish.at, earliest: finish.sooner ? undefined : finish.early },
  ]);
}

function milestoneWait(ref: string, issue: string): readonly [string, string] {
  const cut = ref.indexOf("/");
  return cut < 0 ? [issue, ref] : [ref.slice(0, cut), ref.slice(cut + 1)];
}

// milestoneForecasts projects visible open milestones from recorded work and their waits.
// An absent timeline is in flight; null means it could not be read. Both prevent claiming a finish.
export function milestoneForecasts(
  issue: string,
  milestones: readonly MilestoneRead[],
  now: number,
  reads: ForecastReads,
  clock: WallClock,
  visible?: ReadonlySet<string>
): ReadonlyMap<string, MilestoneForecast> {
  const visiting = new Set<string>();
  const finished = new Map<string, ForecastPart>();
  const issueWork = new Map<string, ForecastPart>();
  function timelineWork(key: string, named?: readonly string[]): ForecastPart {
    if (named === undefined && issueWork.has(key)) return issueWork.get(key);
    const read = reads.timeline(key);
    const finish =
      read === undefined
        ? "pending"
        : read === null
          ? { missing: "1 linked issue unavailable" }
          : workOf(read, now, named);
    if (named === undefined) issueWork.set(key, finish);
    return finish;
  }
  function visit(key: string, milestone: MilestoneRead): ForecastPart {
    if (milestone.done_at !== null) return undefined;
    const address = `${key}/${milestone.id}`;
    if (visiting.has(address)) return { missing: "milestones wait for each other" };
    if (finished.has(address)) return finished.get(address);
    visiting.add(address);
    const answer = readMilestone(key, milestone);
    visiting.delete(address);
    finished.set(address, answer);
    return answer;
  }
  function waitedFor(key: string, ref: string, details?: WaitedMilestone): ForecastPart {
    if (details?.missing) return { missing: "a milestone this waits for was removed" };
    if (
      details &&
      (details.done_at !== null ||
        details.issue_closed_at !== null ||
        details.issue_status === "done")
    )
      return undefined;
    const [targetIssue, targetID] = milestoneWait(ref, key);
    const roster = targetIssue === issue ? milestones : reads.milestones(targetIssue);
    if (roster === undefined) return "pending";
    if (roster === null) return { missing: "1 linked milestone unavailable" };
    const target = roster.find((one) => one.id === targetID);
    if (target === undefined) return { missing: "a milestone this waits for is missing" };
    return visit(targetIssue, target);
  }
  function readMilestone(key: string, milestone: MilestoneRead): ForecastPart {
    const waits: ForecastWaits | undefined = milestone.waits_for;
    const hidden =
      (milestone.omitted_issues ?? 0) +
      (waits?.omitted_issues ?? 0) +
      (waits?.omitted_milestones ?? 0);
    if (hidden > 0)
      return {
        missing: `${hidden} linked ${hidden === 1 ? "issue or milestone" : "issues or milestones"} hidden`,
      };
    const closed = new Set(
      (milestone.issue_details ?? [])
        .filter((member) => member.closed_at !== null || member.status === "done")
        .map((member) => member.key)
    );
    const issues = new Set([...(milestone.issues ?? []), ...(waits?.issues ?? [])]);
    const own = milestone.tasks.length === 0 ? undefined : timelineWork(key, milestone.tasks);
    const linked = [...issues]
      .filter((member) => !closed.has(member))
      .map((member) =>
        member === key ? { missing: "an issue waits for itself" } : timelineWork(member)
      );
    const needed =
      waits?.milestones.map((ref) =>
        waitedFor(
          key,
          ref,
          waits.milestone_details?.find((detail) => detail.ref === ref)
        )
      ) ?? [];
    return latestPart([own, ...linked, ...needed]);
  }

  const result = new Map<string, MilestoneForecast>();
  for (const milestone of milestones) {
    if (visible !== undefined && !visible.has(milestone.id)) continue;
    const part = visit(issue, milestone);
    if (part === undefined || part === "pending") continue;
    if ("missing" in part) result.set(milestone.id, part);
    else {
      const end = milestone.due_date === null ? undefined : dayEnd(milestone.due_date, clock);
      result.set(milestone.id, {
        at: part.at,
        late: end !== undefined && part.earliest !== undefined && part.earliest >= end,
      });
    }
  }
  return result;
}

export function milestoneForecastWords(
  forecast: MilestoneForecast | undefined,
  timeZone?: string
): string | undefined {
  if (forecast === undefined) return undefined;
  if ("missing" in forecast) return `No forecast: ${forecast.missing}`;
  const day = new Intl.DateTimeFormat("en-GB", {
    weekday: "short",
    day: "numeric",
    month: "short",
    timeZone,
  })
    .formatToParts(forecast.at)
    .filter((part) => part.type !== "literal")
    .map((part) => part.value)
    .join(" ");
  return `At the speed so far: ${day}`;
}

interface ForecastQueue {
  active: number;
  readonly waiting: (() => void)[];
}

const queues = new WeakMap<QueryClient, ForecastQueue>();

async function limitedRead<T>(
  client: QueryClient,
  signal: AbortSignal,
  read: () => T | Promise<T>
): Promise<T> {
  const queue = queues.get(client) ?? { active: 0, waiting: [] };
  queues.set(client, queue);
  signal.throwIfAborted();
  const { promise, resolve } = Promise.withResolvers<void>();
  const start = () => {
    queue.active += 1;
    resolve();
  };
  if (queue.active < MAX_FORECAST_READS) start();
  else queue.waiting.push(start);
  await promise;
  try {
    signal.throwIfAborted();
    return await read();
  } finally {
    queue.active -= 1;
    queue.waiting.shift()?.();
  }
}

const forecastReadOptions = {
  staleTime: Number.POSITIVE_INFINITY,
  refetchOnWindowFocus: false,
  refetchOnReconnect: false,
  retry: false,
  retryOnMount: false,
  notifyOnChangeProps: "all",
} as const;

const readerZone = Intl.DateTimeFormat().resolvedOptions().timeZone;
const readerClock = wallClock(readerZone);

// useMilestoneForecasts watches only the timeline and milestone queries that visible open work uses.
export function useMilestoneForecasts(
  issue: string,
  milestones: readonly MilestoneRead[],
  now: number,
  visible?: ReadonlySet<string>
): ReadonlyMap<string, MilestoneForecast> {
  const client = useQueryClient();
  const timelineKeys = new Set<string>();
  const milestoneKeys = new Set<string>();
  const read = milestoneForecasts(
    issue,
    milestones,
    now,
    {
      timeline(key) {
        timelineKeys.add(key);
        const state = client.getQueryState<IssueTimeline>(issueTimelineQuery(key).queryKey);
        return state?.status === "error" ? null : state?.data;
      },
      milestones(key) {
        milestoneKeys.add(key);
        const state = client.getQueryState<MilestoneRead[]>(issueMilestonesQuery(key).queryKey);
        return state?.status === "error" ? null : state?.data;
      },
    },
    readerClock,
    visible
  );
  useQueries({
    queries: [...timelineKeys].map((key) => {
      const query = issueTimelineQuery(key);
      const fetch = query.queryFn;
      if (typeof fetch !== "function") return query;
      return {
        ...query,
        ...forecastReadOptions,
        queryFn: (context: QueryFunctionContext<string[]>) =>
          limitedRead(client, context.signal, () => fetch(context)),
      };
    }),
  });
  useQueries({
    queries: [...milestoneKeys].map((key) => {
      const query = issueMilestonesQuery(key);
      const fetch = query.queryFn;
      if (typeof fetch !== "function") return query;
      return {
        ...query,
        ...forecastReadOptions,
        queryFn: (context: QueryFunctionContext<string[]>) =>
          limitedRead(client, context.signal, () => fetch(context)),
      };
    }),
  });
  return read;
}
