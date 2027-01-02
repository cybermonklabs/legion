import type {
  MilestoneRead,
  TimelineEstimateRatio,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";

import type { WallClock } from "../plan-filter/gantt-time";
import { type MilestoneStanding, milestoneStanding } from "./milestone-standing";
import {
  instant,
  isDone,
  runSpan,
  type Span,
  type TaskState,
  taskState,
} from "./timeline-arithmetic";

export interface MilestoneSpans {
  readonly expected: Span | undefined;
  readonly worked: Span | undefined;
}

type Actor = MilestoneRead["updated_by"];

export interface MilestoneEstimate {
  readonly at: number;
  readonly firstAt: number | undefined;
  readonly setAt: number | undefined;
  readonly setBy: Actor | undefined;
}

export type MilestoneMember = MilestoneRead["issue_details"][number];

export interface MilestoneItem {
  readonly estimate: MilestoneEstimate | undefined;
  readonly key: string;
  readonly members: readonly MilestoneMember[];
  readonly membersMore: number;
  readonly milestone: MilestoneRead;
  readonly sign: TaskState;
  readonly spans: MilestoneSpans;
  readonly standing: MilestoneStanding;
  readonly tasks: readonly TimelineTask[];
  readonly waitsFor: readonly string[];
  readonly waitsMore: number;
}

export type MilestoneRank =
  | { readonly summary: "closed" | "open" }
  | { readonly member: "inside" | "last" };

export interface MilestoneHeading {
  readonly bare: true;
  readonly heading: true;
  readonly key: string;
}

export interface MilestoneArrow {
  readonly from: string;
  readonly fromAt: number;
  readonly rest: boolean;
  readonly to: string;
  readonly toAt: number;
}

export const OUTSIDE_MILESTONES = "milestone-none";

export function milestoneRowKey(id: string): string {
  return `milestone:${id}`;
}

function finished(standing: MilestoneStanding): boolean {
  return standing.state.kind === "done" || standing.state.kind === "finished";
}

function signOf(standing: MilestoneStanding, now: number): TaskState {
  if (finished(standing)) return "done";
  return standing.found.some((task) => taskState(task, now) !== "not_started")
    ? "under_way"
    : "not_started";
}

function timeOf(milestone: MilestoneRead, field: string): number | undefined {
  const value: unknown = Reflect.get(milestone, field);
  return typeof value === "string" ? instant(value) : undefined;
}

function actorOf(milestone: MilestoneRead, field: string): Actor | undefined {
  const value: unknown = Reflect.get(milestone, field);
  if (typeof value !== "object" || value === null) return undefined;
  const id: unknown = Reflect.get(value, "id");
  const kind: unknown = Reflect.get(value, "kind");
  return typeof id === "string" && typeof kind === "string" ? (value as Actor) : undefined;
}

export function milestoneEstimate(milestone: MilestoneRead): MilestoneEstimate | undefined {
  const at = timeOf(milestone, "expected_at");
  if (at === undefined) return undefined;
  return {
    at,
    firstAt: timeOf(milestone, "expected_first_at"),
    setAt: timeOf(milestone, "expected_set_at"),
    setBy: actorOf(milestone, "expected_set_by"),
  };
}

function waitsOf(milestone: MilestoneRead) {
  const waits: Partial<MilestoneRead["waits_for"]> | undefined = milestone.waits_for;
  return {
    issues: waits?.issues ?? [],
    milestones: waits?.milestones ?? [],
    more: waits?.omitted_issues ?? 0,
  };
}

function workedSpan(standing: MilestoneStanding, now: number): Span | undefined {
  const starts = standing.found.flatMap((task) =>
    task.runs.flatMap((run) => {
      if (run.role === "plan" || run.retrospective) return [];
      const span = runSpan(run, now);
      return span === undefined ? [] : [span];
    })
  );
  const from = starts.length === 0 ? undefined : Math.min(...starts.map((span) => span.from));
  const state = standing.state;
  const lastDone = Math.max(
    ...standing.found.flatMap((task) => instant(task.done_at) ?? []),
    ...starts.map((span) => span.to)
  );
  const to = state.kind === "done" ? state.at : state.kind === "finished" ? lastDone : now;
  return from === undefined || to < from ? undefined : { from, to };
}

interface Waiting {
  readonly key: string;
  readonly milestone: MilestoneRead;
  readonly standing: MilestoneStanding;
}

function waitPairs<T extends Waiting>(items: readonly T[]): readonly (readonly [T, T])[] {
  const owner = new Map<string, T>();
  for (const item of items) {
    for (const task of item.standing.found) owner.set(task.key, item);
  }
  const byId = new Map(items.map((item) => [item.milestone.id, item]));
  const pairs = new Map<string, readonly [T, T]>();
  for (const item of items) {
    for (const task of item.standing.found) {
      if (isDone(task)) continue;
      for (const need of task.needs) {
        const from = owner.get(need);
        if (from === undefined || from === item) continue;
        const needed = from.standing.found.find((one) => one.key === need);
        if (needed === undefined || isDone(needed)) continue;
        pairs.set(`${from.key} ${item.key}`, [from, item]);
      }
    }
    for (const id of waitsOf(item.milestone).milestones) {
      const from = byId.get(id);
      if (from === undefined || from === item || finished(from.standing)) continue;
      pairs.set(`${from.key} ${item.key}`, [from, item]);
    }
  }
  return [...pairs.values()];
}

export function milestoneItems(
  milestones: readonly MilestoneRead[],
  all: readonly TimelineTask[],
  own: readonly TimelineTask[],
  planned: ReadonlyMap<string, Span>,
  now: number,
  clock: WallClock,
  ratio: TimelineEstimateRatio | null
): readonly MilestoneItem[] {
  const items = milestones
    .map((milestone) => {
      const standing = milestoneStanding(milestone, all, planned, now, clock, ratio);
      const found = new Set(standing.found.map((task) => task.key));
      const read: Partial<MilestoneRead> = milestone;
      return {
        estimate: milestoneEstimate(milestone),
        key: milestoneRowKey(milestone.id),
        members: read.issue_details ?? [],
        membersMore: read.omitted_issues ?? 0,
        milestone,
        sign: signOf(standing, now),
        standing,
        tasks: own.filter((task) => found.has(task.key)),
        worked: workedSpan(standing, now),
      };
    })
    .sort(
      (one, other) =>
        Number(finished(other.standing)) - Number(finished(one.standing)) ||
        one.milestone.order - other.milestone.order ||
        one.milestone.name.localeCompare(other.milestone.name) ||
        one.milestone.id.localeCompare(other.milestone.id)
    );
  const pairs = waitPairs(items);
  return items.map((whole) => {
    const { worked, ...item } = whole;
    const waited = items.filter((from) => pairs.some(([one, to]) => one === from && to === whole));
    const at = item.estimate?.at;
    const after = Math.max(now, ...waited.flatMap((from) => from.estimate?.at ?? []));
    const from = item.sign === "not_started" && at !== undefined && after < at ? after : now;
    const waits = waitsOf(item.milestone);
    return {
      ...item,
      spans: {
        expected:
          !finished(item.standing) && at !== undefined && at > from ? { from, to: at } : undefined,
        worked,
      },
      waitsFor: [...waited.map((one) => one.milestone.name), ...waits.issues],
      waitsMore: waits.more,
    };
  });
}

export function milestoneRanks(
  keys: readonly string[],
  items: readonly MilestoneItem[]
): ReadonlyMap<string, MilestoneRank> {
  const ranks = new Map<string, MilestoneRank>();
  for (const item of items) {
    const last = item.tasks.at(-1);
    const open = last !== undefined && keys[keys.indexOf(item.key) + 1] === item.tasks[0]?.key;
    ranks.set(item.key, { summary: open ? "open" : "closed" });
    if (!open) continue;
    for (const task of item.tasks) {
      ranks.set(task.key, { member: task === last ? "last" : "inside" });
    }
  }
  return ranks;
}

export function outsideMilestones(
  own: readonly TimelineTask[],
  items: readonly MilestoneItem[]
): readonly TimelineTask[] {
  if (items.length === 0) return own;
  const held = new Set(items.flatMap((item) => item.tasks.map((task) => task.key)));
  return own.filter((task) => !held.has(task.key));
}

export function firstOpenMilestone(
  items: readonly MilestoneItem[],
  now: number
): string | undefined {
  return items.find(
    (item) =>
      !finished(item.standing) &&
      item.standing.found.some((task) => taskState(task, now) !== "not_started")
  )?.key;
}

export function milestoneArrows(items: readonly MilestoneItem[]): readonly MilestoneArrow[] {
  const pairs = waitPairs(items);
  const waits = new Set(pairs.map(([from, to]) => `${from.key} ${to.key}`));
  return pairs.flatMap(([from, to]): MilestoneArrow[] => {
    const fromAt = from.spans.expected?.to;
    const toAt = to.spans.expected?.from;
    if (fromAt === undefined || toAt === undefined) return [];
    if (to.sign !== "not_started" || waits.has(`${to.key} ${from.key}`)) return [];
    return [{ from: from.key, fromAt, rest: true, to: to.key, toAt }];
  });
}
