import type {
  ClaimStep,
  IssueTimeline,
  MilestoneRead,
  MilestoneWaitDetail,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";
import { type Query, useQueries, useQueryClient } from "@tanstack/react-query";
import { isReadRefusal, isRetryableQueryError } from "../../../api/client";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { queryRetryDelay } from "../../../api/query-client";
import { dayEnd, MINUTE, type WallClock, wallClock } from "../plan-filter/gantt-time";
import { milestoneTaskId } from "./milestone-standing";
import {
  countedRuns,
  finishOf,
  forecasts,
  hoursUsed,
  instant,
  isChild,
  isDone,
  timelineTasks,
} from "./timeline-arithmetic";

interface ForecastFinish {
  readonly at: number;
  readonly sooner?: true;
}

interface OmittedWork {
  readonly tasks: number;
  readonly childIssues: number;
}

interface ForecastGaps extends OmittedWork {
  readonly undated: ReadonlySet<string>;
  readonly absent: ReadonlySet<string>;
  readonly wholeIssue: boolean;
}

type GapsByIssue = ReadonlyMap<string, ForecastGaps>;
type NamedWork = Pick<MilestoneRead, "tasks" | "missing_tasks">;

const dependencyWords = {
  child: ["open child issue has no forecast", "open child issues have no forecast"],
  hidden: ["linked issue or milestone hidden", "linked issues or milestones hidden"],
  issue: ["linked issue has no forecast", "linked issues have no forecast"],
  milestone: ["linked milestone has no forecast", "linked milestones have no forecast"],
  missing: ["required milestone missing", "required milestones missing"],
  unavailableIssue: ["linked issue unavailable", "linked issues unavailable"],
  unavailableMilestone: ["linked milestone unavailable", "linked milestones unavailable"],
} as const;
type DependencyKind = keyof typeof dependencyWords;
type DependencyGap = { readonly kind: DependencyKind; readonly count: number };
type DependencyGaps = ReadonlyMap<string, DependencyGap>;

interface IncompleteForecast extends OmittedWork {
  readonly undated: number;
  readonly dependencies?: readonly string[];
}

export type MilestoneForecast =
  | (ForecastFinish & { readonly late: boolean; readonly incomplete?: IncompleteForecast })
  | { readonly missing: string };

interface ForecastReads {
  readonly timeline: (issue: string) => IssueTimeline | null | undefined;
  readonly milestones: (issue: string) => readonly MilestoneRead[] | null | undefined;
}

type ForecastDate = ForecastFinish & { readonly knownAt?: number };
type ForecastPart =
  | ((ForecastDate | { readonly missing: string; readonly cycle?: true }) & {
      readonly gaps?: GapsByIssue;
      readonly dependencies?: DependencyGaps;
      readonly coveredIssues?: ReadonlySet<string>;
    })
  | "pending"
  | undefined;

const MIN_MEASURED_STEPS = 3;

function elapsed(startedAt: string | null, endedAt: string | null): number | undefined {
  const start = instant(startedAt);
  const end = instant(endedAt);
  return start !== undefined && end !== undefined && start <= end ? end - start : undefined;
}

function measuredDurations(task: TimelineTask, now: number): readonly number[] {
  if (task.claim !== undefined)
    return task.claim.steps.flatMap((step) =>
      step.state === "done" ? (elapsed(step.started_at, step.ended_at) ?? []) : []
    );

  if (!isDone(task)) return [];
  const runs = task.runs.filter((run) => run.role !== "plan" && !run.retrospective);
  if (runs.length === 0 || runs.some((run) => elapsed(run.started_at, run.ended_at) === undefined))
    return [];
  return [hoursUsed(task, now)];
}

function taskDone(task: TimelineTask): boolean {
  return task.claim?.state === "done" || task.claim?.state === "dropped" || isDone(task);
}

function remainingStep(step: ClaimStep, median: number, now: number): number {
  if (step.state === "done" || step.state === "dropped") return 0;
  const start = step.state === "running" ? instant(step.started_at) : undefined;
  const elapsed = start === undefined ? 0 : Math.max(now - start, 0);
  return Math.max(median - elapsed, 0);
}

function latestPart(parts: readonly ForecastPart[]): ForecastPart {
  let latest: ForecastFinish | undefined;
  let knownAt: number | undefined;
  let missing: string | undefined;
  const gaps = new Map<string, ForecastGaps>();
  const dependencies = new Map<string, DependencyGap>();
  const coveredIssues = new Set<string>();
  for (const part of parts) {
    if (part === undefined) continue;
    if (part === "pending") return part;
    for (const [key, gap] of part.dependencies ?? []) dependencies.set(key, gap);
    for (const key of part.coveredIssues ?? []) coveredIssues.add(key);
    for (const [issue, count] of part.gaps ?? []) {
      const held = gaps.get(issue);
      gaps.set(issue, {
        undated: new Set([...(held?.undated ?? []), ...count.undated]),
        absent: new Set([...(held?.absent ?? []), ...count.absent]),
        tasks: Math.max(held?.tasks ?? 0, count.tasks),
        childIssues: Math.max(held?.childIssues ?? 0, count.childIssues),
        wholeIssue: (held?.wholeIssue ?? false) || count.wholeIssue,
      });
    }
    if ("missing" in part) {
      if (part.cycle) return part;
      missing ??= part.missing;
      continue;
    }
    const known = part.sooner ? part.knownAt : part.at;
    if (known !== undefined) knownAt = Math.max(knownAt ?? known, known);
    if (
      latest === undefined ||
      part.at > latest.at ||
      (part.at === latest.at && latest.sooner === true)
    ) {
      latest = { at: part.at, ...(part.sooner ? { sooner: true } : {}) };
    }
  }
  for (const key of coveredIssues) dependencies.delete(`child:${key}`);
  const partial = {
    ...(gaps.size > 0 ? { gaps } : {}),
    ...(dependencies.size > 0 ? { dependencies } : {}),
    ...(coveredIssues.size > 0 ? { coveredIssues } : {}),
  };
  if (latest !== undefined) return { ...latest, knownAt, ...partial };
  return missing === undefined ? undefined : { missing, ...partial };
}

function dependencyGap(
  key: string,
  kind: DependencyKind,
  missing: string,
  count = 1
): ForecastPart {
  return { missing, dependencies: new Map([[key, { kind, count }]]) };
}

function workOf(read: IssueTimeline, now: number, named?: NamedWork): ForecastPart {
  if (read.closed_at !== null) return undefined;
  const tasks = timelineTasks(read);
  const own = tasks.filter((task) => !isChild(task) && task.in_plan);
  const openChildren =
    named === undefined
      ? read.child_issues.filter(
          (child) => (child.parent ?? read.issue_key) === read.issue_key && child.status !== "done"
        )
      : [];
  const dependencies = new Map<string, DependencyGap>(
    openChildren.map((child) => [`child:${child.key}`, { kind: "child", count: 1 }])
  );
  const missingChildren =
    openChildren.length > 0
      ? `${read.issue_key} has ${openChildren.length} open child ${openChildren.length === 1 ? "issue" : "issues"}`
      : undefined;
  const names = named === undefined ? undefined : new Set(named.tasks);
  const targets =
    names === undefined ? own : own.filter((task) => names.has(milestoneTaskId(task)));
  const absent = new Set(names);
  for (const task of targets) absent.delete(milestoneTaskId(task));
  const hasAbsent = absent.size > 0;
  const open = targets.filter((task) => !taskDone(task));
  const omittedTasks = read.omitted_tasks;
  const undated = new Set<string>();
  for (const task of named?.missing_tasks ?? []) {
    if (absent.delete(task)) undated.add(task);
  }
  const omittedChildren = named === undefined ? read.omitted_child_issues : 0;
  const omitted =
    (named === undefined ? omittedTasks : Math.min(omittedTasks, absent.size)) + omittedChildren;
  const missingTarget = `${read.issue_key} does not show every task on the milestone`;
  const missingSchedule =
    omitted > 0
      ? `${read.issue_key} has ${omitted} tasks or child issues left out`
      : `${read.issue_key} has unfinished tasks without a forecast`;
  const partial = () => ({
    ...(undated.size === 0 && absent.size === 0 && omitted === 0
      ? {}
      : {
          gaps: new Map([
            [
              read.issue_key,
              {
                undated,
                absent,
                tasks: omittedTasks,
                childIssues: omittedChildren,
                wholeIssue: named === undefined,
              },
            ],
          ]),
        }),
    ...(dependencies.size === 0 ? {} : { dependencies }),
  });
  if (open.length === 0 && !hasAbsent) {
    if (named !== undefined) return undefined;
    if (omitted === 0) {
      if (missingChildren !== undefined) return { missing: missingChildren, ...partial() };
      return dependencyGap(
        `issue:${read.issue_key}`,
        "issue",
        `${read.issue_key} has no ${own.length > 0 ? "open steps" : "steps yet"}`
      );
    }
  }
  const measured = own.flatMap((task) => measuredDurations(task, now)).sort((a, b) => a - b);
  const middle = Math.floor(measured.length / 2);
  const right = measured[middle];
  if (measured.length < MIN_MEASURED_STEPS || right === undefined) {
    for (const task of open) undated.add(milestoneTaskId(task));
    return {
      missing:
        missingChildren ?? `${measured.length} of ${MIN_MEASURED_STEPS} steps finished so far`,
      ...partial(),
    };
  }
  const median = ((measured[Math.floor((measured.length - 1) / 2)] ?? right) + right) / 2;
  const counted = countedRuns(
    read,
    tasks.map((task) => {
      if (isChild(task) || !task.in_plan) return task;
      if (task.claim === undefined) return { ...task, estimate_minutes: median / MINUTE };
      const remaining = task.claim.steps.reduce(
        (sum, step) => sum + remainingStep(step, median, now),
        0
      );
      return { ...task, done: taskDone(task), estimate_minutes: remaining / MINUTE, runs: [] };
    })
  );
  const planned = forecasts(counted.tasks, now);
  const targetKeys = new Set(open.filter((task) => planned.has(task.key)).map((task) => task.key));
  const scheduled = counted.tasks.filter((task) => targetKeys.has(task.key));
  const finish = finishOf(counted.tasks, planned, undefined, now, null, counted.leftOut, scheduled);
  for (const task of open) {
    if (!planned.has(task.key)) undated.add(milestoneTaskId(task));
  }
  if (finish === undefined) {
    return {
      missing:
        missingChildren ??
        (hasAbsent && (open.length === 0 || omitted === 0) ? missingTarget : missingSchedule),
      ...partial(),
    };
  }
  return {
    at: finish.at,
    ...(finish.sooner ? { sooner: true } : {}),
    ...partial(),
  };
}

function milestoneWait(ref: string, issue: string): readonly [string, string] {
  const cut = ref.indexOf("/");
  return cut < 0 ? [issue, ref] : [ref.slice(0, cut), ref.slice(cut + 1)];
}

function countGaps(
  gaps: GapsByIssue | undefined,
  dependencies: DependencyGaps | undefined
): IncompleteForecast {
  let undated = 0;
  let tasks = 0;
  let childIssues = 0;
  for (const count of gaps?.values() ?? []) {
    let unexplained = 0;
    for (const task of count.absent) {
      if (!count.undated.has(task)) unexplained++;
    }
    const accounted = Math.min(count.tasks, unexplained);
    undated += count.undated.size + unexplained - accounted;
    tasks += count.wholeIssue ? count.tasks : accounted;
    childIssues += count.childIssues;
  }
  const totals = new Map<DependencyKind, number>();
  for (const { kind, count } of dependencies?.values() ?? []) {
    totals.set(kind, (totals.get(kind) ?? 0) + count);
  }
  const words = [...totals.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([kind, count]) => `${count} ${dependencyWords[kind][count === 1 ? 0 : 1]}`);
  return { undated, tasks, childIssues, ...(words.length > 0 ? { dependencies: words } : {}) };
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
  function timelineWork(key: string, named?: NamedWork): ForecastPart {
    if (named === undefined && issueWork.has(key)) return issueWork.get(key);
    const read = reads.timeline(key);
    const finish =
      read === undefined
        ? "pending"
        : read === null
          ? dependencyGap(`issue:${key}`, "unavailableIssue", "1 linked issue unavailable")
          : workOf(read, now, named);
    const part =
      named === undefined && finish !== undefined && finish !== "pending"
        ? { ...finish, coveredIssues: new Set([key]) }
        : finish;
    if (named === undefined) issueWork.set(key, part);
    return part;
  }
  function visit(key: string, milestone: MilestoneRead): ForecastPart {
    if (milestone.done_at !== null) return undefined;
    const address = `${key}/${milestone.id}`;
    if (visiting.has(address)) return { missing: "milestones need each other", cycle: true };
    if (finished.has(address)) return finished.get(address);
    visiting.add(address);
    const answer = readMilestone(key, milestone);
    visiting.delete(address);
    finished.set(address, answer);
    return answer;
  }
  function waitedFor(key: string, ref: string, details?: MilestoneWaitDetail): ForecastPart {
    if (
      details &&
      (details.done_at !== null ||
        details.issue_closed_at !== null ||
        details.issue_status === "done")
    )
      return undefined;
    const [targetIssue, targetID] = milestoneWait(ref, key);
    const address = `milestone:${targetIssue}/${targetID}`;
    if (details?.missing)
      return dependencyGap(address, "missing", "a milestone this needs was removed");
    const roster = targetIssue === issue ? milestones : reads.milestones(targetIssue);
    if (roster === undefined) return "pending";
    if (roster === null)
      return dependencyGap(address, "unavailableMilestone", "1 linked milestone unavailable");
    const target = roster.find((one) => one.id === targetID);
    if (target === undefined)
      return dependencyGap(address, "missing", "a milestone this needs is missing");
    return visit(targetIssue, target);
  }
  function readMilestone(key: string, milestone: MilestoneRead): ForecastPart {
    const waits = milestone.waits_for;
    const hidden =
      (milestone.omitted_issues ?? 0) +
      (waits?.omitted_issues ?? 0) +
      (waits?.omitted_milestones ?? 0);
    const hiddenPart =
      hidden === 0
        ? undefined
        : dependencyGap(
            `hidden:${key}/${milestone.id}`,
            "hidden",
            `${hidden} ${dependencyWords.hidden[hidden === 1 ? 0 : 1]}`,
            hidden
          );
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
      return (
        hiddenPart ??
        dependencyGap(
          `milestone:${key}/${milestone.id}`,
          "milestone",
          `${key}’s milestone ${milestone.name} has no work listed`
        )
      );
    }
    const own = milestone.tasks.length === 0 ? undefined : timelineWork(key, milestone);
    const linked = [...issues]
      .filter((member) => !closed.has(member))
      .map<ForecastPart>((member) =>
        member === key ? { missing: "an issue needs itself", cycle: true } : timelineWork(member)
      );
    const needed =
      waits?.milestones.map((ref) =>
        waitedFor(
          key,
          ref,
          waits.milestone_details?.find((detail) => detail.ref === ref)
        )
      ) ?? [];
    return latestPart([hiddenPart, own, ...linked, ...needed]);
  }

  const result = new Map<string, MilestoneForecast>();
  for (const milestone of milestones) {
    if (visible !== undefined && !visible.has(milestone.id)) continue;
    const part = visit(issue, milestone);
    if (part === undefined || part === "pending") continue;
    if ("missing" in part) result.set(milestone.id, { missing: part.missing });
    else {
      const end = milestone.due_date === null ? undefined : dayEnd(milestone.due_date, clock);
      const incomplete =
        part.gaps === undefined && part.dependencies === undefined
          ? undefined
          : countGaps(part.gaps, part.dependencies);
      const at = incomplete === undefined ? part.at : part.knownAt;
      if (at === undefined) {
        result.set(milestone.id, { missing: "some work times are unknown" });
        continue;
      }
      const sooner = incomplete === undefined && part.sooner === true;
      const certain = sooner ? part.knownAt : at;
      result.set(milestone.id, {
        at,
        late: end !== undefined && certain !== undefined && certain >= end,
        ...(sooner ? { sooner: true } : {}),
        ...(incomplete === undefined ? {} : { incomplete }),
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
  if (forecast.incomplete !== undefined) {
    const { undated, tasks, childIssues, dependencies } = forecast.incomplete;
    return [
      `Not before ${day}`,
      undated > 0 ? `${undated} ${undated === 1 ? "task has" : "tasks have"} no forecast` : "",
      tasks > 0 ? `${tasks} ${tasks === 1 ? "task" : "tasks"} left out` : "",
      childIssues > 0
        ? `${childIssues} child ${childIssues === 1 ? "issue" : "issues"} left out`
        : "",
      ...(dependencies ?? []),
    ]
      .filter(Boolean)
      .join(". ");
  }
  return `At the speed so far: ${day}${forecast.sooner === true ? " or sooner" : ""}`;
}

function canRetryForecastRead(error: unknown): boolean {
  return !isReadRefusal(error) && isRetryableQueryError(error);
}

const forecastReadOptions = {
  staleTime: Number.POSITIVE_INFINITY,
  refetchOnWindowFocus: false,
  refetchOnReconnect: false,
  refetchOnMount: ({ state }: Pick<Query, "state">) =>
    state.status === "error" && canRetryForecastRead(state.error) ? "always" : true,
  retry: (failureCount: number, error: unknown) => failureCount < 2 && canRetryForecastRead(error),
  retryDelay: queryRetryDelay,
  retryOnMount: ({ state }: Pick<Query, "state">) => canRetryForecastRead(state.error),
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
