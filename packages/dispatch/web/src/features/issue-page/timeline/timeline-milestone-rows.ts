import type {
  MilestoneRead,
  TimelineEstimateRatio,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";

import type { WallClock } from "../plan-filter/gantt-time";
import { type MilestoneAsk, waitedAsks } from "./milestone-asks";
import type { MilestoneForecast } from "./milestone-forecast";
import { type MilestoneSign, milestoneSign, waitsToStart } from "./milestone-sign";
import { type MilestoneStanding, milestoneStanding } from "./milestone-standing";
import { instant, isDone, runSpan, type Span } from "./timeline-arithmetic";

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
  readonly asks: readonly MilestoneAsk[];
  readonly asksMore: number;
  readonly estimate: MilestoneEstimate | undefined;
  readonly forecast: MilestoneForecast | undefined;
  readonly key: string;
  readonly members: readonly MilestoneMember[];
  readonly membersMore: number;
  readonly milestone: MilestoneRead;
  readonly sign: MilestoneSign;
  readonly spans: MilestoneSpans;
  readonly standing: MilestoneStanding;
  readonly tasks: readonly TimelineTask[];
  readonly waitsForIssues: readonly string[];
  readonly waitsForMilestones: readonly MilestoneRead[];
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

export function memberRowKey(milestoneKey: string, taskKey: string): string {
  return `${milestoneKey}/${taskKey}`;
}

function finished(standing: MilestoneStanding): boolean {
  return standing.state.kind === "done" || standing.state.kind === "finished";
}

export function milestoneEstimate(milestone: MilestoneRead): MilestoneEstimate | undefined {
  const read: Partial<MilestoneRead> = milestone;
  const at = instant(read.expected_at ?? null);
  if (at === undefined) return undefined;
  return {
    at,
    firstAt: instant(read.expected_first_at ?? null),
    setAt: instant(read.expected_set_at ?? null),
    setBy: read.expected_set_by ?? undefined,
  };
}

function waitsOf(milestone: MilestoneRead) {
  const waits: Partial<MilestoneRead["waits_for"]> | undefined = milestone.waits_for;
  return {
    issues: waits?.issues ?? [],
    milestones: waits?.milestones ?? [],
    more: waits?.omitted_issues ?? 0,
    moreAsks: waits?.omitted_asks ?? 0,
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
  ratio: TimelineEstimateRatio | null,
  leftOut = false,
  forecasts: ReadonlyMap<string, MilestoneForecast> = new Map()
): readonly MilestoneItem[] {
  const items = milestones
    .map((milestone) => {
      const standing = milestoneStanding(milestone, all, planned, now, clock, ratio, leftOut);
      const found = new Set(standing.found.map((task) => task.key));
      const read: Partial<MilestoneRead> = milestone;
      return {
        asks: waitedAsks(milestone),
        asksMore: waitsOf(milestone).moreAsks,
        estimate: milestoneEstimate(milestone),
        forecast: forecasts.get(milestone.id),
        key: milestoneRowKey(milestone.id),
        members: read.issue_details ?? [],
        membersMore: read.omitted_issues ?? 0,
        milestone,
        sign: milestoneSign(milestone, standing, now),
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
    const from = waitsToStart(item.sign) && at !== undefined && after < at ? after : now;
    const waits = waitsOf(item.milestone);
    return {
      ...item,
      spans: {
        expected:
          !finished(item.standing) && at !== undefined && at > from ? { from, to: at } : undefined,
        worked,
      },
      waitsForIssues: waits.issues,
      waitsForMilestones: waited.map((one) => one.milestone),
      waitsMore: waits.more,
    };
  });
}

export interface MilestoneRed {
  readonly expected: boolean;
  readonly forecast: boolean;
  readonly late: boolean;
}

export type MilestoneLateness = "late" | "likely_late";

export function stillToDeliver(standing: MilestoneStanding): boolean {
  return standing.state.kind === "open" || standing.state.kind === "empty";
}

export function milestoneRed(item: MilestoneItem, now: number): MilestoneRed {
  const open = stillToDeliver(item.standing);
  const due = item.standing.due;
  const at = item.estimate?.at;
  const forecast = item.forecast;
  return {
    expected: open && at !== undefined && (due === undefined ? at <= now : at >= due),
    forecast:
      open && due !== undefined && forecast !== undefined && "at" in forecast && forecast.late,
    late: open && due !== undefined && now >= due,
  };
}

export function milestoneLateness(item: MilestoneItem, now: number): MilestoneLateness | undefined {
  if (item.standing.due === undefined) return undefined;
  const red = milestoneRed(item, now);
  if (red.late) return "late";
  return red.expected || red.forecast ? "likely_late" : undefined;
}

export function milestoneRanks(
  keys: readonly string[],
  items: readonly MilestoneItem[]
): ReadonlyMap<string, MilestoneRank> {
  const ranks = new Map<string, MilestoneRank>();
  for (const item of items) {
    const last = item.tasks.at(-1);
    const first = item.tasks[0];
    const open =
      first !== undefined && keys[keys.indexOf(item.key) + 1] === memberRowKey(item.key, first.key);
    ranks.set(item.key, { summary: open ? "open" : "closed" });
    if (!open) continue;
    for (const task of item.tasks) {
      ranks.set(memberRowKey(item.key, task.key), { member: task === last ? "last" : "inside" });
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

export function firstOpenMilestone(items: readonly MilestoneItem[]): string | undefined {
  return items.find((item) => item.sign.kind === "under_way")?.key;
}

export function milestoneArrows(items: readonly MilestoneItem[]): readonly MilestoneArrow[] {
  const pairs = waitPairs(items);
  const waits = new Set(pairs.map(([from, to]) => `${from.key} ${to.key}`));
  return pairs.flatMap(([from, to]): MilestoneArrow[] => {
    const fromAt = from.spans.expected?.to;
    const toAt = to.spans.expected?.from;
    if (fromAt === undefined || toAt === undefined) return [];
    if (!waitsToStart(to.sign) || waits.has(`${to.key} ${from.key}`)) return [];
    return [{ from: from.key, fromAt, rest: true, to: to.key, toAt }];
  });
}
