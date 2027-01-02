import type { IssueTimeline, MilestoneRead, TimelineTask } from "@legion/contracts/dispatch-api-v2";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { dayEnd, MINUTE, type WallClock, wallClock } from "../plan-filter/gantt-time";
import {
  countedRuns,
  finishOf,
  forecasts,
  instant,
  isChild,
  isDone,
  timelineTasks,
} from "./timeline-arithmetic";

interface ForecastFinish {
  readonly at: number;
  readonly sooner?: true;
}

export type MilestoneForecast =
  | (ForecastFinish & { readonly late: boolean })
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

type ForecastTask = TimelineTask & {
  readonly claim?: {
    readonly task_id: string;
    readonly state: "not_started" | "under_way" | "done" | "dropped";
    readonly steps: readonly ClaimStep[];
  };
};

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

type ForecastPart = ForecastFinish | { readonly missing: string } | "pending" | undefined;

const MIN_MEASURED_STEPS = 3;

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
  return { at };
}

function claimDone(task: ForecastTask): boolean {
  return task.claim?.state === "done" || task.claim?.state === "dropped" || isDone(task);
}

function latestPart(parts: readonly ForecastPart[]): ForecastPart {
  let latest: ForecastFinish | undefined;
  for (const part of parts) {
    if (part === undefined) continue;
    if (part === "pending" || "missing" in part) return part;
    if (
      latest === undefined ||
      part.at > latest.at ||
      (part.at === latest.at && latest.sooner === true)
    ) {
      latest = part;
    }
  }
  return latest;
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
  if (named === undefined) {
    const openChildren = read.child_issues.filter(
      (child) => (child.parent ?? read.issue_key) === read.issue_key && child.status !== "done"
    ).length;
    if (openChildren > 0)
      return {
        missing: `${read.issue_key} has ${openChildren} open child ${openChildren === 1 ? "issue" : "issues"}`,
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
      : finish.sooner
        ? { at: finish.at, sooner: true }
        : { at: finish.at },
  ]);
}

function milestoneWait(ref: string, issue: string): readonly [string, string] {
  const cut = ref.indexOf("/");
  return cut < 0 ? [issue, ref] : [ref.slice(0, cut), ref.slice(cut + 1)];
}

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
    if (visiting.has(address)) return { missing: "milestones need each other" };
    if (finished.has(address)) return finished.get(address);
    visiting.add(address);
    const answer = readMilestone(key, milestone);
    visiting.delete(address);
    finished.set(address, answer);
    return answer;
  }
  function waitedFor(key: string, ref: string, details?: WaitedMilestone): ForecastPart {
    if (
      details &&
      (details.done_at !== null ||
        details.issue_closed_at !== null ||
        details.issue_status === "done")
    )
      return undefined;
    if (details?.missing) return { missing: "a milestone this needs was removed" };
    const [targetIssue, targetID] = milestoneWait(ref, key);
    const roster = targetIssue === issue ? milestones : reads.milestones(targetIssue);
    if (roster === undefined) return "pending";
    if (roster === null) return { missing: "1 linked milestone unavailable" };
    const target = roster.find((one) => one.id === targetID);
    if (target === undefined) return { missing: "a milestone this needs is missing" };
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
    if (
      milestone.tasks.length === 0 &&
      issues.size === 0 &&
      (waits?.milestones.length ?? 0) === 0
    ) {
      return { missing: `${key}’s milestone ${milestone.name} has no work listed` };
    }
    const own = milestone.tasks.length === 0 ? undefined : timelineWork(key, milestone.tasks);
    const linked = [...issues]
      .filter((member) => !closed.has(member))
      .map((member) =>
        member === key ? { missing: "an issue needs itself" } : timelineWork(member)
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
        ...part,
        late: end !== undefined && part.sooner !== true && part.at >= end,
      });
    }
  }
  return result;
}

export function milestoneForecastWords(
  forecast: MilestoneForecast | undefined,
  dayOf?: string | ((at: number) => string)
): string | undefined {
  if (forecast === undefined) return undefined;
  if ("missing" in forecast) return `No forecast: ${forecast.missing}`;
  const day =
    typeof dayOf === "function"
      ? dayOf(forecast.at)
      : new Intl.DateTimeFormat("en-GB", {
          weekday: "short",
          day: "numeric",
          month: "short",
          timeZone: dayOf,
        })
          .formatToParts(forecast.at)
          .filter((part) => part.type !== "literal")
          .map((part) => part.value)
          .join(" ");
  return `At the speed so far: ${day}${forecast.sooner === true ? " or sooner" : ""}`;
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

type ForecastQueryResult<T> = { readonly data?: T; readonly isError: boolean };

export interface ForecastQueryResults {
  readonly timelines: ReadonlyMap<string, ForecastQueryResult<IssueTimeline> | undefined>;
  readonly milestones: ReadonlyMap<
    string,
    ForecastQueryResult<readonly MilestoneRead[]> | undefined
  >;
}

export function useMilestoneForecasts(
  issue: string,
  milestones: readonly MilestoneRead[],
  now: number,
  visible?: ReadonlySet<string>,
  observed?: ForecastQueryResults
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
        if (observed?.timelines.has(key)) {
          const result = observed.timelines.get(key);
          return result?.isError === true ? null : result?.data;
        }
        timelineKeys.add(key);
        const state = client.getQueryState<IssueTimeline>(issueTimelineQuery(key).queryKey);
        return state?.status === "error" ? null : state?.data;
      },
      milestones(key) {
        if (observed?.milestones.has(key)) {
          const result = observed.milestones.get(key);
          return result?.isError === true ? null : result?.data;
        }
        milestoneKeys.add(key);
        const state = client.getQueryState<MilestoneRead[]>(issueMilestonesQuery(key).queryKey);
        return state?.status === "error" ? null : state?.data;
      },
    },
    readerClock,
    visible
  );
  useQueries({
    queries: [...timelineKeys].map((key) => ({
      ...issueTimelineQuery(key, "background"),
      ...forecastReadOptions,
    })),
  });
  useQueries({
    queries: [...milestoneKeys].map((key) => ({
      ...issueMilestonesQuery(key, "background"),
      ...forecastReadOptions,
    })),
  });
  return read;
}
