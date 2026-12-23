import type { DeliveryComponent, DeliveryPR, DeliverySessionGroup } from "../../../api/types";
import { type ColorFacet, colorKeyFor } from "./colorScale";
import { type Filters, PLACEHOLDER_LABELS, shortRepoLabel } from "./facets";
import { parentAgentLabel } from "./parentAgent";

export const LEFT_AXIS_WIDTH = 80;
export const RIGHT_SLIDER_WIDTH = 44;

export const MIN_LANE_WIDTH_PX = 76;

export const OTHER_LANE = "__other__";
export const MERGES_LANE = "__merges__";

export interface Lane {
  key: string;
  label: string;
  count: number;
}

export interface LaneOptions {
  colorBy: ColorFacet;
  lanes: boolean;
  filters: Filters;
  width: number;
  components: Readonly<Record<string, DeliveryComponent>>;
  sessionGroups: readonly DeliverySessionGroup[];
  chosen?: readonly string[];
}

export function foldLanes(prs: readonly DeliveryPR[], options: LaneOptions): Lane[] {
  const { colorBy, lanes, filters, width, components, sessionGroups, chosen = [] } = options;
  if (!lanes) return [{ key: MERGES_LANE, label: "Merges", count: prs.length }];
  const counts = new Map<string, number>();
  for (const pr of prs) {
    const key = colorKeyFor(pr, colorBy);
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  const allKeys = Array.from(counts.keys());
  const laneLabel = (key: string): string => {
    const placeholder = PLACEHOLDER_LABELS[key];
    if (placeholder !== undefined) return placeholder;
    if (colorBy === "component") return components[key]?.title ?? key;
    if (colorBy === "repo") return shortRepoLabel(allKeys, key);
    if (colorBy === "parentAgent") return parentAgentLabel(key, sessionGroups);
    return key;
  };
  const byPriorityThenCount = (a: [string, number], b: [string, number]) =>
    colorBy === "priority" ? a[0].localeCompare(b[0]) : b[1] - a[1];
  const realEntries = Array.from(counts.entries())
    .filter(([key]) => !(key in PLACEHOLDER_LABELS))
    .sort(byPriorityThenCount);
  const placeholderEntries = Array.from(counts.entries())
    .filter(([key]) => key in PLACEHOLDER_LABELS)
    .sort((a, b) => b[1] - a[1]);

  const skipFold = filters[colorBy].length > 0;

  const available = Math.max(0, width - LEFT_AXIS_WIDTH - RIGHT_SLIDER_WIDTH - MIN_LANE_WIDTH_PX);
  const totalBudget = Math.max(1, Math.floor(available / MIN_LANE_WIDTH_PX));
  const budgetForReal = Math.max(1, totalBudget - placeholderEntries.length);

  const chosenKeys = [...new Set(chosen)];
  let shownReal = realEntries;
  let otherCount: number | null = null;
  if (colorBy === "parentAgent" && chosenKeys.length > 0) {
    shownReal = chosenKeys.flatMap((key) => {
      const count = counts.get(key);
      return count === undefined || key in PLACEHOLDER_LABELS ? [] : [[key, count] as const];
    });
    const rest = realEntries.filter(([key]) => !chosenKeys.includes(key));
    if (rest.length > 0) otherCount = rest.reduce((sum, [, count]) => sum + count, 0);
  } else if (!skipFold && realEntries.length > budgetForReal) {
    shownReal = realEntries.slice(0, budgetForReal - 1);
    otherCount = realEntries.slice(shownReal.length).reduce((sum, [, count]) => sum + count, 0);
  }

  const result: Lane[] = shownReal.map(([key, count]) => ({ key, label: laneLabel(key), count }));
  if (otherCount !== null) result.push({ key: OTHER_LANE, label: "Other", count: otherCount });
  for (const [key, count] of placeholderEntries) {
    result.push({ key, label: laneLabel(key), count });
  }
  return result;
}

export function brushWindow(t0: unknown, t1: unknown): { start: string; end: string } | null {
  if (typeof t0 !== "number" || typeof t1 !== "number") return null;
  if (Number.isNaN(t0) || Number.isNaN(t1)) return null;
  return {
    start: new Date(Math.min(t0, t1)).toISOString(),
    end: new Date(Math.max(t0, t1)).toISOString(),
  };
}
