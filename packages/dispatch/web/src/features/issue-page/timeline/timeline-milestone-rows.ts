import type {
  MilestoneRead,
  TimelineEstimateRatio,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";

import type { WallClock } from "../plan-filter/gantt-time";
import { type MilestoneStanding, milestoneStanding } from "./milestone-standing";
import { instant, isDone, runSpan, type Span, taskState } from "./timeline-arithmetic";

export interface MilestoneSpans {
  readonly expected: Span | undefined;
  readonly worked: Span | undefined;
}

export interface MilestoneItem {
  readonly key: string;
  readonly milestone: MilestoneRead;
  readonly spans: MilestoneSpans;
  readonly standing: MilestoneStanding;
  readonly tasks: readonly TimelineTask[];
}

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

export function milestoneSpans(
  standing: MilestoneStanding,
  planned: ReadonlyMap<string, Span>,
  now: number
): MilestoneSpans {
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
  const worked = from === undefined || to < from ? undefined : { from, to };
  if (state.kind !== "open" || state.finish === undefined) return { expected: undefined, worked };
  const waiting = standing.found.flatMap((task) =>
    isDone(task) ? [] : (planned.get(task.key)?.from ?? [])
  );
  const start = worked !== undefined ? now : waiting.length === 0 ? now : Math.min(...waiting);
  const end = state.finish.at;
  return { expected: end > start ? { from: start, to: end } : undefined, worked };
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
  const items = milestones.map((milestone) => {
    const standing = milestoneStanding(milestone, all, planned, now, clock, ratio);
    const found = new Set(standing.found.map((task) => task.key));
    return {
      key: milestoneRowKey(milestone.id),
      milestone,
      spans: milestoneSpans(standing, planned, now),
      standing,
      tasks: own.filter((task) => found.has(task.key)),
    };
  });
  return items.sort(
    (one, other) =>
      Number(finished(other.standing)) - Number(finished(one.standing)) ||
      one.milestone.order - other.milestone.order ||
      one.milestone.name.localeCompare(other.milestone.name) ||
      one.milestone.id.localeCompare(other.milestone.id)
  );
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
  const owner = new Map<string, MilestoneItem>();
  for (const item of items) {
    for (const task of item.standing.found) owner.set(task.key, item);
  }
  const arrows = new Map<string, MilestoneArrow>();
  for (const item of items) {
    const toAt = item.spans.expected?.from;
    if (toAt === undefined) continue;
    for (const task of item.standing.found) {
      if (isDone(task)) continue;
      for (const need of task.needs) {
        const from = owner.get(need);
        const fromAt = from?.spans.expected?.to;
        const needed = from?.standing.found.find((one) => one.key === need);
        if (from === undefined || from === item || fromAt === undefined) continue;
        if (needed === undefined || isDone(needed)) continue;
        arrows.set(`${from.key} ${item.key}`, {
          from: from.key,
          fromAt,
          rest: true,
          to: item.key,
          toAt,
        });
      }
    }
  }
  return [...arrows.values()];
}
