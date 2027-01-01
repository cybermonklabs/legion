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
        return need === undefined ? [] : [endOf(need, held)];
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

export type Undated =
  | { readonly kind: "itself" }
  | { readonly kind: "circle"; readonly next: string }
  | { readonly kind: "estimate" | "outside" | "date"; readonly cause: string };

function circles(tasks: readonly TimelineTask[]): ReadonlyMap<string, Undated> {
  const open = new Map(
    tasks.filter((task) => task.done_at === null).map((task) => [task.key, task] as const)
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
      if (need === undefined || seen.has(key) || need.done_at !== null) continue;
      seen.add(key);
      if (!need.in_plan) return { cause: key, kind: "outside" };
      if (need.estimate_minutes === null) return { cause: key, kind: "estimate" };
      if (circled.has(key)) dateless ??= key;
      next.push(...need.needs);
    }
    return dateless === undefined ? undefined : { cause: dateless, kind: "date" };
  };
  const undated = new Map<string, Undated>();
  for (const task of tasks) {
    if (!task.in_plan || task.done_at !== null) continue;
    const why =
      circled.get(task.key) ?? (task.estimate_minutes === null ? undefined : reason(task));
    if (why !== undefined) undated.set(task.key, why);
  }
  return undated;
}

export interface Arrow {
  readonly at: number;
  readonly from: string;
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
    if (task.done_at !== null || bar === undefined || bar.to <= bar.from) return [];
    const last = task.needs.reduce<Arrow | undefined>((held, key) => {
      const need = byKey.get(key);
      const end = planned.get(key)?.to;
      if (need === undefined || key === task.key || need.done_at !== null || end === undefined) {
        return held;
      }
      return held === undefined || end > held.at
        ? { at: end, from: key, start: bar.from, to: task.key }
        : held;
    }, undefined);
    return last === undefined ? [] : [last];
  });
}

export interface Waits {
  readonly more: number;
  readonly need: string;
}

export function waitsFor(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>
): ReadonlyMap<string, Waits> {
  const byKey = new Map(tasks.map((task) => [task.key, task]));
  const waits = new Map<string, Waits>();
  for (const task of tasks) {
    const bar = planned.get(task.key);
    if (taskState(task) !== "not_started" || bar === undefined || bar.to <= bar.from) continue;
    const open = [...new Set(task.needs)].flatMap((key) => {
      const need = byKey.get(key);
      return need === undefined || key === task.key || need.done_at !== null ? [] : [need];
    });
    const last = open.reduce<TimelineTask | undefined>(
      (held, need) =>
        held === undefined ||
        (planned.get(need.key)?.to ?? Number.NEGATIVE_INFINITY) >
          (planned.get(held.key)?.to ?? Number.NEGATIVE_INFINITY)
          ? need
          : held,
      undefined
    );
    if (last !== undefined) waits.set(task.key, { more: open.length - 1, need: last.key });
  }
  return waits;
}

export interface Finish {
  readonly at: number;
  readonly late: number | undefined;
  readonly unestimated: number;
}

export function finishOf(
  tasks: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  due: number | undefined
): Finish | undefined {
  const ends = tasks.flatMap((task) =>
    task.done_at === null ? (planned.get(task.key)?.to ?? []) : []
  );
  if (ends.length === 0) return undefined;
  const at = Math.max(...ends);
  const unestimated = tasks.filter(
    (task) => task.in_plan && task.done_at === null && task.estimate_minutes === null
  ).length;
  const late = due === undefined ? undefined : Math.max(0, Math.ceil((at - due) / DAY));
  return { at, late, unestimated };
}

export function pastDue(planned: Span | undefined, due: number | undefined): Span | undefined {
  if (planned === undefined || due === undefined || planned.to <= due) return undefined;
  return { from: Math.max(planned.from, due), to: planned.to };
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

export interface AgentSlice extends Span {
  readonly roles: ReadonlyMap<TimelineRole, number>;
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
  readonly roles: ReadonlyMap<TimelineRole, number>;
  readonly total: number;
}

function agentMoments(tasks: readonly TimelineTask[], now: number): readonly AgentMoment[] {
  const spans = tasks.flatMap((task) =>
    task.runs.flatMap((run) => {
      const span = runSpan(run, now);
      return span === undefined || !run.session_id || span.to <= span.from
        ? []
        : [{ role: run.role, session: run.session_id, span }];
    })
  );
  const points = [...new Set(spans.flatMap(({ span }) => [span.from, span.to]))].sort(
    (a, b) => a - b
  );
  return points.slice(0, -1).map((from, index): AgentMoment => {
    const to = points[index + 1] ?? from;
    const bySession = new Map<string, { readonly role: TimelineRole; readonly start: number }>();
    for (const { role, session, span } of spans) {
      if (span.from > from || span.to < to) continue;
      const held = bySession.get(session);
      if (held === undefined || span.from > held.start) {
        bySession.set(session, { role, start: span.from });
      }
    }
    const roles = new Map<TimelineRole, number>();
    for (const { role } of bySession.values()) roles.set(role, (roles.get(role) ?? 0) + 1);
    return { from, roles, to, total: bySession.size };
  });
}

export function agentsAtOnce(
  tasks: readonly TimelineTask[],
  from: number,
  to: number,
  now: number
): AgentsAtOnce {
  const open = new Set(
    tasks.flatMap((task) =>
      task.runs.flatMap((run) =>
        runOpen(run) && (instant(run.started_at) ?? now) <= now ? run.session_id || [] : []
      )
    )
  ).size;
  const moments = agentMoments(tasks, now);
  const most = moments.reduce((highest, moment) => Math.max(highest, moment.total), open);
  const hours = agentHours(tasks, now);
  if (to <= from) return { hours, most, open, slices: [] };
  const count = Math.min(MOST_SLICES, Math.ceil((to - from) / SLICE));
  const width = (to - from) / count;
  const slices = Array.from({ length: count }, (_unused, index): AgentSlice => {
    const start = from + index * width;
    const end = start + width;
    const highest = moments.reduce<AgentMoment | undefined>(
      (held, moment) =>
        Math.min(end, moment.to) > Math.max(start, moment.from) && moment.total > (held?.total ?? 0)
          ? moment
          : held,
      undefined
    );
    return { from: start, roles: highest?.roles ?? new Map(), to: end, total: highest?.total ?? 0 };
  });
  return { hours, most, open, slices };
}

function agentHours(tasks: readonly TimelineTask[], now: number): number {
  const bySession = new Map<string, Span[]>();
  for (const run of tasks.flatMap((task) => task.runs)) {
    const span = runSpan(run, now);
    if (span === undefined || !run.session_id) continue;
    bySession.set(run.session_id, [...(bySession.get(run.session_id) ?? []), span]);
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
  const minutes = Math.round(span / MINUTE);
  if (minutes < 60) return `${minutes}m`;
  if (hours < 10) return `${Math.round(hours * 10) / 10}h`;
  return `${Math.round(hours)}h`;
}
