import type {
  IssueTimeline,
  TimelineChildIssue,
  TimelineEstimateRatio,
  TimelineOutput,
  TimelineRun,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";
import { HOUR, MINUTE } from "../plan-filter/gantt-time";

export type TimelineRole = TimelineRun["role"];

export type TimelinePullRequest = Extract<TimelineOutput, { kind: "pull_request" }>;

export type TimelineDocument = Extract<TimelineOutput, { kind: "document" }>;

export const DAY = 24 * HOUR;

export const ROLES: readonly TimelineRole[] = [
  "plan",
  "implement",
  "test",
  "review",
  "accept",
  "merge",
];

export const ZOOM_SPANS = { all: undefined, two_weeks: 14 * DAY, four_days: 4 * DAY } as const;
export type Zoom = keyof typeof ZOOM_SPANS;

export const SINCE_SPANS = {
  off: undefined,
  day: DAY,
  three_days: 3 * DAY,
  week: 7 * DAY,
} as const;
export type Since = keyof typeof SINCE_SPANS;

export interface Span {
  readonly from: number;
  readonly to: number;
}

export type TaskState = "done" | "under_way" | "not_started";

export function instant(at: string | null): number | undefined {
  if (at === null) return undefined;
  const parsed = Date.parse(at);
  return Number.isNaN(parsed) ? undefined : parsed;
}

export function runSpan(run: TimelineRun, now: number): Span | undefined {
  const from = instant(run.started_at);
  if (from === undefined || endNotKnown(run)) return undefined;
  const end = instant(run.ended_at) ?? now;
  return { from, to: Math.max(from, end) };
}

export function endNotKnown(run: TimelineRun): boolean {
  return (
    run.result !== null &&
    instant(run.ended_at) === undefined &&
    instant(run.started_at) !== undefined
  );
}

export function runOpen(run: TimelineRun): boolean {
  return run.result === null && run.ended_at === null && instant(run.started_at) !== undefined;
}

export function uncovered(span: Span, spans: readonly Span[]): readonly Span[] {
  const gaps: Span[] = [];
  let reached = span.from;
  for (const { from, to } of [...spans].sort((one, other) => one.from - other.from)) {
    if (from > reached) gaps.push({ from: reached, to: Math.min(from, span.to) });
    reached = Math.max(reached, to);
    if (reached >= span.to) break;
  }
  if (reached < span.to) gaps.push({ from: reached, to: span.to });
  return gaps.filter((gap) => gap.to > gap.from);
}

function unionLength(spans: readonly Span[]): number {
  let total = 0;
  let reached = Number.NEGATIVE_INFINITY;
  for (const { from, to } of [...spans].sort((one, other) => one.from - other.from)) {
    if (to <= reached) continue;
    total += to - Math.max(from, reached);
    reached = to;
  }
  return total;
}

function inHours(run: TimelineRun): boolean {
  return run.role !== "plan" && !run.retrospective;
}

export function hoursUsed(task: TimelineTask, now: number): number {
  return unionLength(
    task.runs.flatMap((run) => {
      const span = inHours(run) ? runSpan(run, now) : undefined;
      return span === undefined ? [] : [span];
    })
  );
}

/** Whether hoursUsed is only a lower bound: a run it counts has a result and no end. */
export function hoursUnknown(task: TimelineTask): boolean {
  return task.runs.some((run) => inHours(run) && endNotKnown(run));
}

export function sendsBack(run: TimelineRun): boolean {
  return run.role === "test" || run.role === "review";
}

export function sentBack(task: TimelineTask): number {
  return task.runs.filter((run) => run.result === "failed" && sendsBack(run)).length;
}

function agentOf(run: TimelineRun): string | undefined {
  return run.session_id || run.agent || undefined;
}

export function agentCount(task: TimelineTask, now: number): number {
  if (taskState(task, now) === "not_started") return 0;
  return new Set(task.runs.flatMap((run) => agentOf(run) ?? [])).size;
}

export function timelineTaskId(task: TimelineTask): string {
  return task.issue_key === undefined ? task.key : `${task.issue_key}/${task.key}`;
}

export function isChild(task: TimelineTask): boolean {
  return task.issue_key !== undefined;
}

export function isDone(task: TimelineTask): boolean {
  return task.done ?? task.done_at !== null;
}

export function timelineTasks(read: {
  readonly issue_key: string;
  readonly tasks: readonly TimelineTask[];
}): readonly TimelineTask[] {
  const keys = new Set(read.tasks.map(timelineTaskId));
  const needOf = (task: TimelineTask, need: string): string => {
    const local = task.issue_key === undefined ? need : `${task.issue_key}/${need}`;
    const cut = need.indexOf("/");
    if (cut === -1 || keys.has(local)) return local;
    return need.slice(0, cut) === read.issue_key ? need.slice(cut + 1) : need;
  };
  return read.tasks.map((task) => ({
    ...task,
    key: timelineTaskId(task),
    needs: task.needs.map((need) => needOf(task, need)),
    ...(isChild(task) && task.issue_closed_at !== undefined
      ? { done: true, done_at: task.issue_closed_at }
      : {}),
  }));
}

/** An issue under it's runs: its own run list, else the runs of its tasks. */
export function childRuns(
  child: TimelineChildIssue,
  tasks: readonly TimelineTask[]
): readonly TimelineRun[] {
  return (
    child.runs ??
    tasks
      .filter((task) => task.issue_key === child.key)
      .flatMap((task) => task.runs)
      .sort((one, other) => (one.started_at ?? "").localeCompare(other.started_at ?? ""))
  );
}

export interface CountedRuns {
  /** The tasks, those of the issues under it without runs or outputs (their rows draw those), then a task of its own for each run of an issue under it and for each folded span. */
  readonly tasks: readonly TimelineTask[];
  /** The read left runs out: past a child's newest, past the folded spans' limit, a folded run with no end, or every child's runs. */
  readonly leftOut: boolean;
}

/** Every run the read holds, in the one list that the tasks at once, the places held and the finish read. */
export function countedRuns(read: IssueTimeline, tasks = timelineTasks(read)): CountedRuns {
  const alone = (issue: string, key: string, run: TimelineRun, done: boolean): TimelineTask => ({
    done,
    done_at: null,
    estimate_minutes: null,
    in_plan: false,
    issue_key: issue,
    key,
    label: "",
    large_pull_request: null,
    needs: [],
    outputs: [],
    runs: [run],
    sent_back: 0,
    slow_first_run_hours: null,
    under_way: !done && run.role !== "plan" && run.started_at !== null,
  });
  const children = read.child_issues;
  return {
    leftOut:
      read.omitted_folded_agent_spans > 0 ||
      children.some((child) => (child.omitted_runs ?? 0) > 0) ||
      (children.length > 0 && read.folded_agent_spans === null),
    tasks: [
      ...tasks.map((task) => (isChild(task) ? { ...task, outputs: [], runs: [] } : task)),
      ...children.flatMap((child) =>
        childRuns(child, tasks).map((run, index) =>
          alone(
            child.key,
            `#${child.key} ${index}`,
            run,
            child.closed_at !== null || child.status === "done"
          )
        )
      ),
      // The server folds the runs of children that are done, closed or not started, and a span
      // does not say which: an open one holds no place, as no run of a done task does.
      ...(read.folded_agent_spans ?? []).map((span, index) =>
        alone(
          "+folded",
          `+folded ${index}`,
          {
            agent: "",
            attempt: 1,
            ended_at: span.to,
            result: span.to === null ? null : "passed",
            role: span.role,
            session_id: `+folded ${index}`,
            started_at: span.from,
          },
          true
        )
      ),
    ],
  };
}

export function openNeeds(tasks: readonly TimelineTask[]): ReadonlyMap<string, readonly string[]> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  return new Map(
    tasks.map((task) => {
      const open = [...new Set(task.needs)].filter((key) => {
        const need = byKey.get(key);
        return key !== task.key && need !== undefined && !isDone(need);
      });
      return [task.key, open];
    })
  );
}

export const COLUMN_ROOM = 8;

export const MANY_OUTPUTS = 20;

export interface OutputColumn {
  readonly documents: number;
  readonly from: number;
  readonly merged: number;
  readonly opened: number;
  readonly to: number;
}

function outputAt(output: TimelineOutput): number | undefined {
  return output.kind === "document"
    ? instant(output.at)
    : (instant(output.merged_at) ?? instant(output.opened_at) ?? instant(output.closed_at));
}

export function outputColumns(
  outputs: readonly TimelineOutput[],
  from: number,
  to: number,
  room: number
): readonly OutputColumn[] | undefined {
  if (room <= 0 || to <= from || outputs.length <= MANY_OUTPUTS) return undefined;
  const place = (at: number) => ((at - from) / (to - from)) * room;
  const shown = outputs
    .flatMap((output) => outputAt(output) ?? [])
    .filter((at) => at >= from && at <= to)
    .sort((one, other) => one - other);
  if (
    !shown.some((at, index) => index > 0 && place(at) - place(shown[index - 1] ?? at) < COLUMN_ROOM)
  ) {
    return undefined;
  }
  const count = Math.max(1, Math.floor(room / COLUMN_ROOM));
  const width = (to - from) / count;
  const columns = Array.from({ length: count }, (_unused, index) => ({
    documents: 0,
    from: from + index * width,
    merged: 0,
    opened: 0,
    to: from + (index + 1) * width,
  }));
  const at = (time: number | undefined) =>
    time === undefined || time < from || time > to
      ? undefined
      : columns[Math.min(count - 1, Math.floor((time - from) / width))];
  for (const output of outputs) {
    if (output.kind === "document") {
      const column = at(instant(output.at));
      if (column !== undefined) column.documents += 1;
      continue;
    }
    const merged = at(instant(output.merged_at));
    if (merged !== undefined) merged.merged += 1;
    const opened = at(instant(output.opened_at));
    if (opened !== undefined) opened.opened += 1;
  }
  return columns.filter((column) => column.merged + column.opened + column.documents > 0);
}

export const FOLD_AFTER = 5;

export interface Fold {
  readonly key: string;
  readonly tasks: readonly TimelineTask[];
}

export function foldRuns(
  tasks: readonly TimelineTask[],
  now: number
): readonly (TimelineTask | Fold)[] {
  const rows: (TimelineTask | Fold)[] = [];
  let run: TimelineTask[] = [];
  let held: string | undefined;
  const close = () => {
    const first = run[0];
    if (first === undefined || run.length <= FOLD_AFTER) rows.push(...run);
    else rows.push({ key: `+${first.key}`, tasks: run });
    run = [];
  };
  for (const task of tasks) {
    const group =
      task.estimate_minutes === null && taskState(task, now) === "not_started" ? "" : undefined;
    if (group !== held) close();
    held = group;
    if (group === undefined) rows.push(task);
    else run.push(task);
  }
  close();
  const idleFold = (row: TimelineTask | Fold) => "tasks" in row;
  let worked = -1;
  rows.forEach((row, index) => {
    if (!("tasks" in row) && taskState(row, now) !== "not_started") worked = index;
  });
  const before = rows.slice(0, worked + 1);
  return [
    ...before.filter((row) => !idleFold(row)),
    ...before.filter(idleFold),
    ...rows.slice(worked + 1),
  ];
}

export interface TaskCounts {
  readonly done: number;
  readonly notStarted: number;
  readonly underWay: number;
}

export function taskCounts(tasks: readonly TimelineTask[], now: number): TaskCounts {
  const states = tasks.filter((task) => !isChild(task)).map((task) => taskState(task, now));
  return {
    done: states.filter((state) => state === "done").length,
    notStarted: states.filter((state) => state === "not_started").length,
    underWay: states.filter((state) => state === "under_way").length,
  };
}

export function waitingOn(tasks: readonly TimelineTask[]): ReadonlyMap<string, number> {
  const counts = new Map<string, number>();
  for (const task of tasks) {
    if (isDone(task)) continue;
    for (const key of new Set(task.needs)) {
      if (key !== task.key) counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  return counts;
}

export function idleSince(task: TimelineTask, now: number): number | undefined {
  if (
    taskState(task, now) !== "under_way" ||
    task.runs.some((run) => runOpen(run) || (run.role !== "plan" && endNotKnown(run)))
  ) {
    return undefined;
  }
  const ends = task.runs.flatMap((run) =>
    run.role === "plan" ? [] : (runSpan(run, now)?.to ?? [])
  );
  const last = ends.length === 0 ? undefined : Math.max(...ends);
  return last === undefined || now - last <= DAY ? undefined : last;
}

export function taskState(task: TimelineTask, now: number): TaskState {
  if (isDone(task)) return "done";
  if (task.claim?.state === "under_way") return "under_way";
  return task.runs.some((run) => run.role !== "plan" && (instant(run.started_at) ?? now) <= now)
    ? "under_way"
    : "not_started";
}

export function expectedMinutes(
  task: TimelineTask,
  ratio: TimelineEstimateRatio | null | undefined
): number | undefined {
  return task.estimate_minutes === null ? undefined : task.estimate_minutes * (ratio?.median ?? 1);
}

export function ranAtOnce(tasks: readonly TimelineTask[], now: number): number {
  const steps = tasks.flatMap((task) => {
    const merged: { from: number; to: number }[] = [];
    const spans = task.runs
      .flatMap((run) => (run.role === "plan" ? [] : (runSpan(run, now) ?? [])))
      .filter((span) => span.from < now)
      .map((span) => ({ from: span.from, to: Math.min(span.to, now) }))
      .sort((one, other) => one.from - other.from);
    for (const span of spans) {
      const last = merged.at(-1);
      if (last !== undefined && span.from <= last.to) last.to = Math.max(last.to, span.to);
      else merged.push({ ...span });
    }
    return merged.flatMap(({ from, to }) => [
      { at: from, step: 1 },
      { at: to, step: -1 },
    ]);
  });
  let best = 0;
  let held = 0;
  for (const { step } of steps.sort((one, other) => one.at - other.at || one.step - other.step)) {
    held += step;
    best = Math.max(best, held);
  }
  return best;
}

export function mostAtOnce(tasks: readonly TimelineTask[], now: number): number {
  return Math.max(ranAtOnce(tasks, now), 1);
}

function datedTasks(tasks: readonly TimelineTask[]): ReadonlySet<string> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  const dated = new Map<string, boolean>();
  const isDated = (task: TimelineTask, seen: ReadonlySet<string>): boolean => {
    const held = dated.get(task.key);
    if (held !== undefined) return held;
    if (seen.has(task.key)) return false;
    const through = new Set([...seen, task.key]);
    const answer =
      isDone(task) ||
      (!isChild(task) &&
        task.in_plan &&
        task.estimate_minutes !== null &&
        task.needs.every((key) => {
          const need = byKey.get(key);
          return need === undefined || isDated(need, through);
        }));
    dated.set(task.key, answer);
    return answer;
  };
  return new Set(tasks.filter((task) => isDated(task, new Set())).map((task) => task.key));
}

function runsNow(task: TimelineTask, now: number): boolean {
  return task.runs.some(
    (run) => run.role !== "plan" && runOpen(run) && (instant(run.started_at) ?? now) <= now
  );
}

export function slotHolders(tasks: readonly TimelineTask[], now: number): readonly TimelineTask[] {
  const dated = datedTasks(tasks);
  return tasks.filter((task) => !isDone(task) && !dated.has(task.key) && runsNow(task, now));
}

export function unplannedCount(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  of: readonly TimelineTask[] = tasks
): number {
  const dated = datedTasks(tasks);
  return of.filter((task) => !isDone(task) && dated.has(task.key) && !planned.has(task.key)).length;
}

export function forecasts(
  tasks: readonly TimelineTask[],
  now: number,
  ratio?: TimelineEstimateRatio | null
): ReadonlyMap<string, Span> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  const dated = datedTasks(tasks);
  const slots = mostAtOnce(tasks, now) - slotHolders(tasks, now).length;
  const ends = new Map<string, number>();
  const planned = new Map<string, Span>();
  const left = (task: TimelineTask): number =>
    Math.max((expectedMinutes(task, ratio) ?? 0) * MINUTE - hoursUsed(task, now), 0);
  const needsOf = (task: TimelineTask): readonly string[] =>
    task.needs.filter((key) => key !== task.key && byKey.has(key));
  const start = (task: TimelineTask, from: number): number => {
    const to = from + left(task);
    planned.set(task.key, { from, to });
    ends.set(task.key, to);
    return to;
  };
  for (const task of tasks) {
    if (isDone(task)) ends.set(task.key, instant(task.done_at) ?? now);
  }
  const open = tasks.filter((task) => !isDone(task) && dated.has(task.key));
  const going = (task: TimelineTask): boolean => runsNow(task, now);
  let running = open.filter(going).map((task) => start(task, now));
  let waiting = open.filter((task) => !going(task));
  let at = now;
  while (waiting.length > 0) {
    running = running.filter((end) => end > at);
    const ready = waiting.filter((task) =>
      needsOf(task).every((key) => (ends.get(key) ?? Number.POSITIVE_INFINITY) <= at)
    );
    const starting = ready.slice(0, Math.max(0, slots - running.length));
    if (starting.length > 0) {
      running = [...running, ...starting.map((task) => start(task, at))];
      waiting = waiting.filter((task) => !starting.includes(task));
      continue;
    }
    const later = [
      ...running,
      ...waiting.flatMap((task) =>
        needsOf(task).flatMap((key) => {
          const end = ends.get(key);
          return end !== undefined && end > at ? [end] : [];
        })
      ),
    ];
    if (later.length === 0) break;
    at = Math.min(...later);
  }
  return planned;
}

export type Undated =
  | { readonly kind: "itself" }
  | { readonly kind: "circle"; readonly next: string }
  | { readonly kind: "estimate" | "outside" | "date" | "child"; readonly cause: string };

function circles(tasks: readonly TimelineTask[]): ReadonlyMap<string, Undated> {
  const open = new Map(
    tasks.filter((task) => !isDone(task)).map((task) => [task.key, task] as const)
  );
  const needsOf = (task: TimelineTask) =>
    task.needs.flatMap((key) => {
      const need = open.get(key);
      return need === undefined ? [] : [need];
    });
  const reaches = (from: TimelineTask, to: string): boolean => {
    const seen = new Set<string>();
    const next = needsOf(from);
    for (let need = next.pop(); need !== undefined; need = next.pop()) {
      if (need.key === to) return true;
      if (seen.has(need.key)) continue;
      seen.add(need.key);
      next.push(...needsOf(need));
    }
    return false;
  };
  const found = new Map<string, Undated>();
  for (const task of open.values()) {
    if (task.needs.includes(task.key)) {
      found.set(task.key, { kind: "itself" });
      continue;
    }
    const next = needsOf(task).find((need) => reaches(need, task.key));
    if (next !== undefined) found.set(task.key, { kind: "circle", next: next.key });
  }
  return found;
}

export function undatedTasks(tasks: readonly TimelineTask[]): ReadonlyMap<string, Undated> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  const circled = circles(tasks);
  const reason = (task: TimelineTask): Undated | undefined => {
    const seen = new Set([task.key]);
    const next = [...task.needs];
    let dateless: string | undefined;
    for (let key = next.shift(); key !== undefined; key = next.shift()) {
      const need = byKey.get(key);
      if (need === undefined || seen.has(key) || isDone(need)) continue;
      seen.add(key);
      if (isChild(need)) return { cause: key, kind: "child" };
      if (!need.in_plan) return { cause: key, kind: "outside" };
      if (need.estimate_minutes === null) return { cause: key, kind: "estimate" };
      if (circled.has(key)) dateless ??= key;
      next.push(...need.needs);
    }
    return dateless === undefined ? undefined : { cause: dateless, kind: "date" };
  };
  const undated = new Map<string, Undated>();
  for (const task of tasks) {
    if (!task.in_plan || isDone(task) || isChild(task)) continue;
    const why =
      circled.get(task.key) ?? (task.estimate_minutes === null ? undefined : reason(task));
    if (why !== undefined) undated.set(task.key, why);
  }
  return undated;
}

export interface Arrow {
  readonly at: number;
  readonly from: string;
  readonly last: boolean;
  readonly start: number;
  readonly to: string;
}

export function needArrows(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>
): readonly Arrow[] {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  return tasks.flatMap((task): Arrow[] => {
    const bar = planned.get(task.key);
    if (isDone(task) || bar === undefined || bar.to <= bar.from) return [];
    const all = [...new Set(task.needs)].flatMap((key): Arrow[] => {
      const need = byKey.get(key);
      const end = planned.get(key)?.to;
      return need === undefined || key === task.key || isDone(need) || end === undefined
        ? []
        : [{ at: end, from: key, last: false, start: bar.from, to: task.key }];
    });
    const last = all.reduce<Arrow | undefined>(
      (held, arrow) => (held === undefined || arrow.at > held.at ? arrow : held),
      undefined
    );
    return all.map((arrow) => (arrow === last ? { ...arrow, last: true } : arrow));
  });
}

export function freedBy(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  now: number
): ReadonlyMap<string, string> {
  const open = tasks.filter((task) => !isDone(task) && planned.has(task.key));
  const endOf = (key: string) => planned.get(key)?.to;
  const freed = new Map<string, string>();
  for (const task of open) {
    const start = planned.get(task.key)?.from;
    if (start === undefined || start <= now || taskState(task, now) !== "not_started") continue;
    if (task.needs.some((key) => key !== task.key && endOf(key) === start)) continue;
    const freeing = open.find((other) => other.key !== task.key && endOf(other.key) === start);
    if (freeing !== undefined) freed.set(task.key, freeing.key);
  }
  return freed;
}

export interface Waits {
  readonly more: number;
  readonly need: string;
}

export function waitsFor(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  now: number
): ReadonlyMap<string, Waits> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  const waits = new Map<string, Waits>();
  const endOf = (key: string) => planned.get(key)?.to ?? Number.POSITIVE_INFINITY;
  for (const task of tasks) {
    if (isChild(task) || taskState(task, now) !== "not_started") continue;
    const open = [...new Set(task.needs)].flatMap((key) => {
      const need = byKey.get(key);
      return need === undefined || key === task.key || isDone(need) ? [] : [need];
    });
    const last = open.reduce<TimelineTask | undefined>(
      (held, need) => (held === undefined || endOf(need.key) > endOf(held.key) ? need : held),
      undefined
    );
    if (last !== undefined) waits.set(task.key, { more: open.length - 1, need: last.key });
  }
  return waits;
}

export type Lateness = "in_time" | "may_be_late" | "late";

export interface Finish {
  readonly at: number;
  readonly early: number;
  readonly last: number;
  readonly lateness: Lateness | undefined;
  /** A counted run has a result and no end, or the read left runs out: the finish may come sooner and is never "late". */
  readonly sooner: boolean;
  /** The latest expected time the owners gave the milestones that are not done. */
  readonly milestones?: true;
  readonly undated: number;
  readonly unestimated: number;
}

/** Why the issue has no finish date. */
export type NoFinish =
  | { readonly reason: "left_out"; readonly tasks: number; readonly children: number }
  | { readonly reason: "held"; readonly holders: number }
  | { readonly reason: "milestone"; readonly count: number };

/** A milestone as the issue's finish reads it: done, and its owner's expected time. */
export interface MilestoneEnd {
  readonly done: boolean;
  readonly expectedAt: number | undefined;
}

function lastEnd(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>
): number | undefined {
  const ends = tasks.flatMap((task) => (isDone(task) ? [] : (planned.get(task.key)?.to ?? [])));
  return ends.length === 0 ? undefined : Math.max(...ends);
}

export function latenessOf(
  early: number,
  last: number,
  due: number | undefined,
  sooner = false
): Lateness | undefined {
  if (due === undefined) return undefined;
  if (early >= due && !sooner) return "late";
  return last >= due ? "may_be_late" : "in_time";
}

export function finishOf(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  due: number | undefined,
  now: number,
  ratio?: TimelineEstimateRatio | null,
  leftOut = false,
  of: readonly TimelineTask[] = tasks
): Finish | undefined {
  const at = lastEnd(of, planned);
  if (at === undefined || unplannedCount(tasks, planned, of) > 0) return undefined;
  const endWith = (times: number) =>
    ratio === null || ratio === undefined
      ? at
      : (lastEnd(of, forecasts(tasks, now, { ...ratio, median: times })) ?? at);
  const sooner =
    leftOut ||
    tasks.some((task) =>
      task.runs.some(
        (run) =>
          run.role !== "plan" &&
          endNotKnown(run) &&
          (of === tasks ||
            of.includes(task) ||
            (instant(run.started_at) ?? Number.NEGATIVE_INFINITY) < at)
      )
    );
  const early = sooner ? at : Math.min(at, endWith(ratio?.q25 ?? 1));
  const last = sooner ? at : Math.max(at, endWith(ratio?.q75 ?? 1));
  const unestimated = of.filter(
    (task) => !isChild(task) && task.in_plan && !isDone(task) && task.estimate_minutes === null
  ).length;
  const estimated = new Set(
    of.flatMap((task) => (task.estimate_minutes === null ? [] : [task.key]))
  );
  const undated = [...undatedTasks(tasks).keys()].filter((key) => estimated.has(key)).length;
  const lateness = latenessOf(early, last, due, sooner);
  return { at, early, last, lateness, sooner, undated, unestimated };
}

/** The issue's finish, the reason it has none, or undefined where it has nothing to date. */
export function issueFinish(
  read: { readonly omitted_child_issues: number; readonly omitted_tasks: number },
  counted: CountedRuns,
  planned: ReadonlyMap<string, Span>,
  due: number | undefined,
  now: number,
  ratio?: TimelineEstimateRatio | null,
  milestones: readonly MilestoneEnd[] = []
): Finish | NoFinish | undefined {
  const open = milestones.filter((one) => !one.done);
  if (open.length > 0) {
    const count = open.filter((one) => one.expectedAt === undefined).length;
    if (count > 0) return { count, reason: "milestone" };
    const at = Math.max(...open.flatMap((one) => one.expectedAt ?? []));
    return {
      at,
      early: at,
      last: at,
      lateness: latenessOf(at, at, due),
      milestones: true,
      sooner: false,
      undated: 0,
      unestimated: 0,
    };
  }
  if (read.omitted_tasks > 0 || read.omitted_child_issues > 0) {
    return { children: read.omitted_child_issues, reason: "left_out", tasks: read.omitted_tasks };
  }
  const { leftOut, tasks } = counted;
  const finish = finishOf(tasks, planned, due, now, ratio, leftOut);
  if (finish !== undefined) return finish;
  const holders = slotHolders(tasks, now).length;
  return holders > 0 && unplannedCount(tasks, planned) > 0
    ? { holders, reason: "held" }
    : undefined;
}

export function lateChain(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  due: number | undefined,
  now: number
): ReadonlySet<string> {
  const open = new Map(
    tasks.flatMap((task) => {
      const bar = planned.get(task.key);
      return !isDone(task) && bar !== undefined ? [[task.key, { bar, task }] as const] : [];
    })
  );
  const endOf = (key: string) => open.get(key)?.bar.to ?? Number.NEGATIVE_INFINITY;
  const last = [...open.keys()].reduce<string | undefined>(
    (held, key) => (held === undefined || endOf(key) > endOf(held) ? key : held),
    undefined
  );
  const chain = new Set<string>();
  if (due === undefined || last === undefined || endOf(last) < due) return chain;
  for (let key: string | undefined = last; key !== undefined && !chain.has(key); ) {
    chain.add(key);
    const held = open.get(key);
    if (held === undefined || held.bar.from <= now || taskState(held.task, now) === "under_way")
      break;
    const start = held.bar.from;
    const need = [...new Set(held.task.needs)]
      .filter((other) => other !== key && endOf(other) <= start)
      .reduce<string | undefined>(
        (best, other) => (best === undefined || endOf(other) > endOf(best) ? other : best),
        undefined
      );
    const freed =
      need !== undefined && endOf(need) === start
        ? undefined
        : [...open.keys()].find((other) => !chain.has(other) && endOf(other) === start);
    key = freed ?? need;
  }
  return chain;
}

export interface Lane {
  readonly lane: number;
  readonly lanes: number;
}

export function runLanes(spans: readonly Span[]): readonly Lane[] {
  const order = spans
    .map((span, index) => ({ from: span.from, index, to: Math.max(span.to, span.from + 1) }))
    .sort((one, other) => one.from - other.from || one.index - other.index);
  const lanes: Lane[] = spans.map(() => ({ lane: 0, lanes: 1 }));
  let group: { index: number; lane: number }[] = [];
  let ends: number[] = [];
  let reach = Number.NEGATIVE_INFINITY;
  const close = () => {
    for (const { index, lane } of group) lanes[index] = { lane, lanes: ends.length };
    group = [];
    ends = [];
  };
  for (const span of order) {
    if (span.from >= reach) close();
    reach = group.length === 0 ? span.to : Math.max(reach, span.to);
    const free = ends.findIndex((end) => end <= span.from);
    const lane = free === -1 ? ends.length : free;
    ends[lane] = span.to;
    group.push({ index: span.index, lane });
  }
  close();
  return lanes;
}

export type AgentRole = TimelineRole | "outside";

/** A time when a session that Legion did not launch was at work. */
export interface AgentPresence {
  readonly session: string;
  readonly span: Span;
}

export interface AgentSlice extends Span {
  readonly roles: ReadonlyMap<AgentRole, number>;
  readonly total: number;
}

export interface AgentsAtOnce {
  readonly hours: number;
  readonly most: number;
  readonly open: number;
  readonly slices: readonly AgentSlice[];
}

const SLICE = 30 * MINUTE;
const MOST_SLICES = 160;

interface AgentMoment extends Span {
  readonly roles: ReadonlyMap<AgentRole, number>;
  readonly total: number;
}

interface AgentSpan {
  readonly role: AgentRole;
  readonly session: string;
  readonly span: Span;
}

function agentSpans(
  tasks: readonly TimelineTask[],
  now: number,
  outside: readonly AgentPresence[]
): readonly AgentSpan[] {
  const spans: AgentSpan[] = [];
  for (const task of tasks) {
    for (const run of task.runs) {
      const span = runSpan(run, now);
      const session = agentOf(run);
      if (span !== undefined && session !== undefined && span.to > span.from) {
        spans.push({ role: run.role, session, span });
      }
    }
  }
  for (const { session, span } of outside) {
    if (span.to >= span.from) spans.push({ role: "outside", session, span });
  }
  return spans;
}

function agentMoments(
  tasks: readonly TimelineTask[],
  now: number,
  outside: readonly AgentPresence[]
): readonly AgentMoment[] {
  const spans = agentSpans(tasks, now, outside);
  const points = [...new Set(spans.flatMap(({ span }) => [span.from, span.to]))].sort(
    (a, b) => a - b
  );
  const lasts = (index: number) => (spans[index]?.span.to ?? 0) > (spans[index]?.span.from ?? 0);
  const starts = spans
    .map((_span, index) => index)
    .filter(lasts)
    .sort(
      (one, other) => (spans[one]?.span.from ?? 0) - (spans[other]?.span.from ?? 0) || one - other
    );
  const ending = new Map<number, number[]>();
  const single = new Map<number, number[]>();
  for (const [index, { span }] of spans.entries()) {
    const by = lasts(index) ? ending : single;
    const held = by.get(span.to);
    if (held === undefined) by.set(span.to, [index]);
    else held.push(index);
  }
  const active = new Map<string, number[]>();
  const chosen = new Map<string, AgentRole>();
  const roles = new Map<AgentRole, number>();
  const count = (role: AgentRole, step: number) => {
    const next = (roles.get(role) ?? 0) + step;
    if (next === 0) roles.delete(role);
    else roles.set(role, next);
  };
  const choose = (session: string) => {
    const held = active.get(session) ?? [];
    let best: number | undefined;
    for (const index of held) {
      const from = spans[index]?.span.from ?? 0;
      const bestFrom = best === undefined ? undefined : (spans[best]?.span.from ?? 0);
      if (bestFrom === undefined || from > bestFrom || (from === bestFrom && index < (best ?? 0))) {
        best = index;
      }
    }
    const before = chosen.get(session);
    const after = best === undefined ? undefined : spans[best]?.role;
    if (before === after) return;
    if (before !== undefined) count(before, -1);
    if (after === undefined) chosen.delete(session);
    else {
      chosen.set(session, after);
      count(after, 1);
    }
  };
  const enter = (index: number): string => {
    const session = spans[index]?.session ?? "";
    const held = active.get(session);
    if (held === undefined) active.set(session, [index]);
    else held.push(index);
    return session;
  };
  const leave = (index: number): string => {
    const session = spans[index]?.session ?? "";
    const held = active.get(session) ?? [];
    const at = held.indexOf(index);
    if (at >= 0) held.splice(at, 1);
    if (held.length === 0) active.delete(session);
    return session;
  };
  const moments: AgentMoment[] = [];
  let next = 0;
  for (const [place, from] of points.entries()) {
    const touched = new Set<string>();
    for (const index of ending.get(from) ?? []) touched.add(leave(index));
    while (next < starts.length && (spans[starts[next] ?? 0]?.span.from ?? 0) === from) {
      touched.add(enter(starts[next] ?? 0));
      next += 1;
    }
    for (const session of touched) choose(session);
    const writes = single.get(from) ?? [];
    if (writes.length > 0) {
      const writers = new Set(writes.map(enter));
      for (const session of writers) choose(session);
      moments.push({ from, roles: new Map(roles), to: from, total: chosen.size });
      for (const index of writes) leave(index);
      for (const session of writers) choose(session);
    }
    const to = points[place + 1];
    if (to !== undefined) moments.push({ from, roles: new Map(roles), to, total: chosen.size });
  }
  return moments;
}

export function agentsAtOnce(
  tasks: readonly TimelineTask[],
  from: number,
  to: number,
  now: number,
  outside: readonly AgentPresence[] = []
): AgentsAtOnce {
  const open = new Set(
    tasks.flatMap((task) =>
      task.runs.flatMap((run) =>
        runOpen(run) && (instant(run.started_at) ?? now) <= now ? (agentOf(run) ?? []) : []
      )
    )
  ).size;
  const moments = agentMoments(tasks, now, outside);
  const most = moments.reduce((highest, moment) => Math.max(highest, moment.total), open);
  const hours = agentHours(tasks, now);
  if (to <= from) return { hours, most, open, slices: [] };
  const count = Math.min(MOST_SLICES, Math.ceil((to - from) / SLICE));
  const width = (to - from) / count;
  const slices: AgentSlice[] = [];
  let first = 0;
  for (let index = 0; index < count; index += 1) {
    const start = from + index * width;
    const last = index === count - 1;
    const end = last ? to : start + width;
    while (first < moments.length && endsBefore(moments[first], start)) first += 1;
    let highest: AgentMoment | undefined;
    for (let at = first; at < moments.length; at += 1) {
      const moment = moments[at];
      if (moment === undefined || moment.from > end) break;
      const point = moment.to === moment.from;
      if (moment.from === end && !(last && point)) break;
      const inside = point
        ? moment.from >= start
        : Math.min(end, moment.to) > Math.max(start, moment.from);
      if (inside && moment.total > (highest?.total ?? 0)) {
        highest = moment;
      }
    }
    slices.push({
      from: start,
      roles: highest?.roles ?? new Map(),
      to: end,
      total: highest?.total ?? 0,
    });
  }
  return { hours, most, open, slices };
}

function endsBefore(moment: AgentMoment | undefined, start: number): boolean {
  if (moment === undefined) return false;
  return moment.to < start || (moment.to === start && moment.to > moment.from);
}

function agentHours(tasks: readonly TimelineTask[], now: number): number {
  const bySession = new Map<string, Span[]>();
  for (const run of tasks.flatMap((task) => task.runs)) {
    const span = runSpan(run, now);
    const agent = agentOf(run);
    if (span === undefined || agent === undefined) continue;
    const held = bySession.get(agent);
    if (held === undefined) bySession.set(agent, [span]);
    else held.push(span);
  }
  return [...bySession.values()].reduce((total, spans) => total + unionLength(spans), 0);
}

export interface PullRequestMarks {
  readonly merged?: number;
  readonly open?: Span;
  readonly waits?: Span;
}

export function pullRequestMarks(pull: TimelinePullRequest, now: number): PullRequestMarks {
  const merged = instant(pull.merged_at);
  const review = instant(pull.first_review_at);
  const known = [pull.opened_at, pull.first_review_at, pull.merged_at, pull.closed_at].flatMap(
    (at) => instant(at) ?? []
  );
  const start = known.length === 0 ? undefined : Math.min(...known);
  const end = merged ?? instant(pull.closed_at) ?? (pull.state === "open" ? now : undefined);
  const last = end ?? (known.length === 0 ? undefined : Math.max(...known));
  const waitEnd = review ?? (pull.awaits_first_review ? last : undefined);
  const waits =
    start === undefined || waitEnd === undefined || waitEnd <= start
      ? undefined
      : { from: start, to: waitEnd };
  const openFrom = waits?.to ?? start;
  return {
    ...(merged === undefined ? {} : { merged }),
    ...(openFrom === undefined || last === undefined || last <= openFrom
      ? {}
      : { open: { from: openFrom, to: last } }),
    ...(waits === undefined ? {} : { waits }),
  };
}

export function outputTimes(output: TimelineOutput): readonly number[] {
  const times =
    output.kind === "document"
      ? [output.at]
      : [output.opened_at, output.first_review_at, output.merged_at, output.closed_at];
  return times.flatMap((at) => instant(at) ?? []);
}

export function taskTimes(task: TimelineTask): readonly number[] {
  const times = [task.done_at, ...task.runs.flatMap((run) => [run.started_at, run.ended_at])];
  return [...times.flatMap((at) => instant(at) ?? []), ...task.outputs.flatMap(outputTimes)];
}

export function changedAfter(times: readonly number[], cut: number): boolean {
  return times.some((at) => at >= cut);
}

export function firstZoom(
  tasks: readonly TimelineTask[],
  outputs: readonly TimelineOutput[],
  now: number
): Zoom {
  const times = [...tasks.flatMap(taskTimes), ...outputs.flatMap(outputTimes)];
  if (times.length === 0) return "all";
  const began = Math.min(...times);
  const ran = Math.max(
    Number.NEGATIVE_INFINITY,
    ...tasks.flatMap((task) => task.runs.flatMap((run) => runSpan(run, now)?.to ?? []))
  );
  for (const zoom of ["four_days", "two_weeks"] as const) {
    const reach = ZOOM_SPANS[zoom];
    if (now - began > reach && ran >= now - reach) return zoom;
  }
  return "all";
}

/** The time a chart shows: from the zoom's reach (or its first time) to its ends, which it cuts at
 *  the zoom's reach past now once one of them is more than two weeks away; `held` are times it
 *  always reaches, whatever the cut, and `back`, where given, is the reach in place of the zoom's. */
export function timeWindow(
  times: readonly number[],
  ends: readonly number[],
  now: number,
  zoom: Zoom,
  held: readonly number[] = [],
  back: number | undefined = ZOOM_SPANS[zoom]
): Span {
  const reach = back;
  const from = reach === undefined ? Math.min(now, ...times) - DAY / 3 : now - reach;
  const end = Math.max(now, ...ends);
  const cut = reach === undefined || end - now <= ZOOM_SPANS.two_weeks ? end : now + reach;
  const future = Math.max(cut, ...held);
  return { from, to: future + (future - from) * 0.03 };
}

export function hoursWords(span: number, down = false): string {
  const round = down ? Math.floor : Math.round;
  const hours = span / HOUR;
  const minutes = round(span / MINUTE);
  if (minutes < 60) return `${minutes}m`;
  if (hours < 10) return `${round(hours * 10) / 10}h`;
  return `${round(hours)}h`;
}
