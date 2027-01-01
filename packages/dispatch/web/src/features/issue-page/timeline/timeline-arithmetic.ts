import type {
  TimelineOutput,
  TimelinePullRequest,
  TimelineRole,
  TimelineRun,
  TimelineTask,
} from "../../../api/types";

export const MINUTE = 60_000;
export const HOUR = 60 * MINUTE;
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
  if (from === undefined) return undefined;
  const end = instant(run.ended_at) ?? (run.result === null ? now : from);
  return { from, to: Math.max(from, end) };
}

export function runOpen(run: TimelineRun): boolean {
  return run.result === null && run.ended_at === null && instant(run.started_at) !== undefined;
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

export function hoursUsed(task: TimelineTask, now: number): number {
  return unionLength(
    task.runs.flatMap((run) => {
      const span = run.role === "plan" ? undefined : runSpan(run, now);
      return span === undefined ? [] : [span];
    })
  );
}

export function sentBack(task: TimelineTask): number {
  return task.runs.filter(
    (run) => run.result === "failed" && (run.role === "test" || run.role === "review")
  ).length;
}

export function agentCount(task: TimelineTask): number {
  return new Set(task.runs.flatMap((run) => run.session_id || [])).size;
}

export function taskState(task: TimelineTask): TaskState {
  if (task.done_at !== null) return "done";
  return task.runs.length > 0 ? "under_way" : "not_started";
}

export function forecasts(tasks: readonly TimelineTask[], now: number): ReadonlyMap<string, Span> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  const ends = new Map<string, number | undefined>();
  const planned = new Map<string, Span>();
  const endOf = (task: TimelineTask, seen: ReadonlySet<string>): number | undefined => {
    if (ends.has(task.key)) return ends.get(task.key);
    if (seen.has(task.key)) return undefined;
    let end: number | undefined;
    if (task.done_at !== null) {
      end = instant(task.done_at) ?? now;
    } else if (task.in_plan && task.estimate_minutes !== null) {
      const held = new Set([...seen, task.key]);
      const needed = task.needs.flatMap((key) => {
        const need = byKey.get(key);
        return need === undefined || key === task.key ? [] : [endOf(need, held)];
      });
      if (needed.every((one) => one !== undefined)) {
        const from = Math.max(now, ...needed);
        end = from + Math.max(task.estimate_minutes * MINUTE - hoursUsed(task, now), 0);
        planned.set(task.key, { from, to: end });
      }
    }
    ends.set(task.key, end);
    return end;
  };
  for (const task of tasks) endOf(task, new Set());
  return planned;
}

export function waitsOnUnestimated(tasks: readonly TimelineTask[]): ReadonlySet<string> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  const unestimated = (task: TimelineTask): boolean =>
    task.done_at === null && (!task.in_plan || task.estimate_minutes === null);
  const reaches = (task: TimelineTask): boolean => {
    const seen = new Set([task.key]);
    const next = [...task.needs];
    for (let key = next.pop(); key !== undefined; key = next.pop()) {
      const need = byKey.get(key);
      if (need === undefined || seen.has(key)) continue;
      seen.add(key);
      if (unestimated(need)) return true;
      if (need.done_at === null) next.push(...need.needs);
    }
    return false;
  };
  return new Set(
    tasks
      .filter((task) => task.in_plan && task.done_at === null && task.estimate_minutes !== null)
      .filter(reaches)
      .map((task) => task.key)
  );
}

export interface Arrow {
  readonly from: string;
  readonly to: string;
  readonly at: number;
}

export function needArrows(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  now: number
): readonly Arrow[] {
  return tasks.flatMap((task): Arrow[] => {
    const own = planned.get(task.key);
    if (own === undefined || task.runs.length > 0) return [];
    const latest = task.needs
      .flatMap((key) => {
        const end = planned.get(key)?.to;
        return end === undefined || end <= now ? [] : [{ end, key }];
      })
      .sort((one, other) => other.end - one.end)[0];
    return latest === undefined || Math.abs(latest.end - own.from) >= MINUTE
      ? []
      : [{ at: own.from, from: latest.key, to: task.key }];
  });
}

export interface AgentSlice extends Span {
  readonly roles: ReadonlyMap<TimelineRole, number>;
  readonly total: number;
}

export interface AgentsAtOnce {
  readonly most: number;
  readonly open: number;
  readonly slices: readonly AgentSlice[];
}

const SLICE = 30 * MINUTE;
const MOST_SLICES = 160;

export function agentsAtOnce(
  tasks: readonly TimelineTask[],
  from: number,
  now: number
): AgentsAtOnce {
  const runs = tasks.flatMap((task) => task.runs);
  const open = runs.filter(runOpen).length;
  if (now <= from) return { most: 0, open, slices: [] };
  const count = Math.min(MOST_SLICES, Math.ceil((now - from) / SLICE));
  const width = (now - from) / count;
  const spans = runs.flatMap((run) => {
    const span = runSpan(run, now);
    return span === undefined ? [] : [{ role: run.role, span }];
  });
  const slices = Array.from({ length: count }, (_unused, index): AgentSlice => {
    const start = from + index * width;
    const end = start + width;
    const roles = new Map<TimelineRole, number>();
    let total = 0;
    for (const { role, span } of spans) {
      const share = Math.max(0, Math.min(end, span.to) - Math.max(start, span.from)) / width;
      if (share <= 0) continue;
      roles.set(role, (roles.get(role) ?? 0) + share);
      total += share;
    }
    return { from: start, roles, to: end, total };
  });
  return { most: Math.max(0, ...slices.map((slice) => slice.total)), open, slices };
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

export function firstZoom(times: readonly number[], now: number): Zoom {
  return times.length > 0 && now - Math.min(...times) > ZOOM_SPANS.four_days ? "four_days" : "all";
}

export function timeWindow(
  times: readonly number[],
  ends: readonly number[],
  now: number,
  zoom: Zoom
): Span {
  const reach = ZOOM_SPANS[zoom];
  const from = reach === undefined ? Math.min(now, ...times) - DAY / 3 : now - reach;
  const end = Math.max(now, ...ends);
  const future = reach === undefined ? end : Math.min(end, now + reach);
  return { from, to: future + (future - from) * 0.03 };
}

export function hoursWords(span: number): string {
  const hours = span / HOUR;
  if (hours < 1) return `${Math.round(hours * 60)}m`;
  if (hours < 10) return `${Math.round(hours * 10) / 10}h`;
  return `${Math.round(hours)}h`;
}
