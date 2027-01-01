import type {
  MilestoneRead,
  TimelineEstimateRatio,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";

import type { WallClock } from "../plan-filter/gantt-time";
import { type MilestoneStanding, milestoneStanding } from "./milestone-standing";
import type { Span } from "./timeline-arithmetic";

export interface MilestoneItem {
  readonly key: string;
  readonly milestone: MilestoneRead;
  readonly standing: MilestoneStanding;
  readonly tasks: readonly TimelineTask[];
}

export function milestoneRowKey(id: string): string {
  return `milestone:${id}`;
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
  return [...milestones]
    .sort(
      (one, other) =>
        one.order - other.order ||
        one.name.localeCompare(other.name) ||
        one.id.localeCompare(other.id)
    )
    .map((milestone) => {
      const standing = milestoneStanding(milestone, all, planned, now, clock, ratio);
      const found = new Set(standing.found.map((task) => task.key));
      return {
        key: milestoneRowKey(milestone.id),
        milestone,
        standing,
        tasks: own.filter((task) => found.has(task.key)),
      };
    });
}

export function outsideMilestones(
  own: readonly TimelineTask[],
  items: readonly MilestoneItem[]
): readonly TimelineTask[] {
  if (items.length === 0) return own;
  const held = new Set(items.flatMap((item) => item.tasks.map((task) => task.key)));
  return own.filter((task) => !held.has(task.key));
}
