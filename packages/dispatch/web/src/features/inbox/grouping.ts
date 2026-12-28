import { ASK_URGENCIES_ASCENDING, URGENCY_LABELS } from "../../components/list/urgency-words";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxFilterField } from "../refs/page-routes";
import {
  INBOX_TYPE_VALUES,
  type InboxDimension,
  type InboxFilterType,
  type InboxGroupBy,
  type InboxSort,
  inboxFilterType,
  NO_FILTER_VALUE,
} from "../refs/routes";
import {
  answeredWaitingOn,
  type InboxListRow,
  rowAssignee,
  rowId,
  rowLastActivityAt,
  rowPriority,
  rowProject,
  rowType,
  rowUrgency,
} from "./list-row";
import { INBOX_SECTIONS, type InboxSection, sectionOf, UNASSIGNED_FILTER_VALUE } from "./sections";
import { isSnoozed } from "./snooze";

export interface InboxGroup {
  key: string;
  label: string | undefined;
  rows: readonly InboxListRow[];
}

export interface GroupingContext {
  now: number;
  titles: Record<InboxSection, string>;
  viewer: string;
}

export const LATER_GROUP_KEY = "later";

export const DEFAULT_FOLDED_GROUPS: readonly string[] = [LATER_GROUP_KEY];

export const ALL_GROUP_KEY = "all";

export function dimensionValue(
  row: InboxListRow,
  dimension: InboxDimension,
  viewer: string
): string {
  if (dimension === "priority") {
    const { level } = rowPriority(row);
    return level === null ? NO_FILTER_VALUE : `P${level}`;
  }
  if (dimension === "urgency") {
    return rowUrgency(row) ?? NO_FILTER_VALUE;
  }
  if (dimension === "type") {
    return inboxFilterType(rowType(row));
  }
  if (dimension === "project") {
    return rowProject(row) ?? NO_FILTER_VALUE;
  }
  return rowAssignee(row, viewer) ?? UNASSIGNED_FILTER_VALUE;
}

export const TYPE_LABELS: Record<InboxFilterType, string> = {
  approval: "Approval",
  decision: "Decision",
  question: "Question",
  reply: "Threads",
};

export function dimensionValueLabel(dimension: InboxDimension, value: string): string {
  if (value === NO_FILTER_VALUE) {
    if (dimension === "priority") return "No priority";
    if (dimension === "urgency") return "No urgency";
    return "No project";
  }
  if (value === UNASSIGNED_FILTER_VALUE) return "Unassigned";
  if (dimension === "urgency") return URGENCY_LABELS[value as keyof typeof URGENCY_LABELS] ?? value;
  if (dimension === "type") return TYPE_LABELS[value as keyof typeof TYPE_LABELS] ?? value;
  return value;
}

export const DIMENSION_LABELS: Record<InboxDimension, string> = {
  assignee: "Assignee",
  priority: "Priority",
  project: "Project",
  type: "Type",
  urgency: "Urgency",
};

function valueRank(dimension: InboxDimension, value: string): number {
  if (value === NO_FILTER_VALUE || value === UNASSIGNED_FILTER_VALUE)
    return Number.MAX_SAFE_INTEGER;
  if (dimension === "priority") return Number(value.slice(1));
  if (dimension === "urgency") {
    const ascending = (ASK_URGENCIES_ASCENDING as readonly string[]).indexOf(value);
    return ascending < 0 ? -1 : ASK_URGENCIES_ASCENDING.length - 1 - ascending;
  }
  if (dimension === "type") return (INBOX_TYPE_VALUES as readonly string[]).indexOf(value);
  return 0;
}

function compareValues(dimension: InboxDimension, left: string, right: string): number {
  const ranked = valueRank(dimension, left) - valueRank(dimension, right);
  if (ranked !== 0) return ranked;
  return left === right ? 0 : left.localeCompare(right);
}

function priorityOf(row: InboxListRow) {
  if (row.kind === "ask") return row.ask.priority_rank;
  if (row.kind === "thread") return row.thread.priority_rank;
  return undefined;
}

function comparePriority(left: InboxListRow, right: InboxListRow): number {
  const a = priorityOf(left);
  const b = priorityOf(right);
  if (!a || !b) return Number(Boolean(a)) - Number(Boolean(b));
  if (a.rank !== b.rank) return a.rank < b.rank ? -1 : 1;
  return a.id === b.id ? 0 : a.id < b.id ? -1 : 1;
}

export function compareRows(left: InboxListRow, right: InboxListRow, sort: InboxSort, viewer: string) {
  if (sort !== "newest") {
    const byField = sort === "priority-rank"
      ? comparePriority(left, right)
      : compareValues(sort, dimensionValue(left, sort, viewer), dimensionValue(right, sort, viewer));
    if (byField !== 0) return byField;
  }
  const byTime = compareTimestamps(rowLastActivityAt(right), rowLastActivityAt(left));
  return byTime !== 0 ? byTime : rowId(left).localeCompare(rowId(right));
}

export function bandKey(row: InboxListRow, by: InboxGroupBy, { now, viewer }: GroupingContext) {
  if (row.kind === "ask" && isSnoozed(row.ask, now)) return LATER_GROUP_KEY;
  if (by === "none") return ALL_GROUP_KEY;
  if (by === "waiting-on") return sectionOf(row, now) ?? NO_FILTER_VALUE;
  if (by === "priority-rank") {
    const priority = priorityOf(row);
    return priority ? `priority:${priority.id}` : NO_FILTER_VALUE;
  }
  return dimensionValue(row, by, viewer);
}

export function compareBands(
  left: InboxListRow,
  right: InboxListRow,
  by: InboxGroupBy,
  context: GroupingContext
) {
  const a = bandKey(left, by, context);
  const b = bandKey(right, by, context);
  if (a === b) return 0;
  if (a === LATER_GROUP_KEY) return 1;
  if (b === LATER_GROUP_KEY) return -1;
  if (by === "priority-rank") return comparePriority(left, right);
  if (by === "waiting-on") {
    const order: readonly string[] = INBOX_SECTIONS;
    return order.indexOf(a) - order.indexOf(b);
  }
  return by === "none" ? 0 : compareValues(by, a, b);
}

export function bandLabel(
  by: InboxGroupBy,
  key: string,
  row: InboxListRow,
  titles: Record<InboxSection, string>
): string | undefined {
  if (key === LATER_GROUP_KEY) return titles.later;
  if (by === "none") return undefined;
  if (by === "priority-rank") return priorityOf(row)?.name ?? "No priority";
  if (by === "waiting-on") return titles[key as InboxSection] ?? key;
  if (by === "type" && key !== "reply") return `${dimensionValueLabel(by, key)}s`;
  return dimensionValueLabel(by, key);
}

export function filterCounts(
  rows: readonly InboxListRow[],
  field: InboxDimension,
  matchesOtherFields: (row: InboxListRow) => boolean,
  viewer: string
): ReadonlyMap<string, number> {
  const counts = new Map<string, number>();
  for (const row of rows) {
    if (!matchesOtherFields(row)) continue;
    const value = dimensionValue(row, field, viewer);
    counts.set(value, (counts.get(value) ?? 0) + 1);
    if (field === "assignee" && row.kind === "answered") {
      const waiting = answeredWaitingOn(row.answered) ?? UNASSIGNED_FILTER_VALUE;
      if (waiting !== value) counts.set(waiting, (counts.get(waiting) ?? 0) + 1);
    }
  }
  return counts;
}

export type InboxFilters = Partial<Record<InboxFilterField, readonly string[]>>;

export function fieldNarrows(
  chosen: readonly string[] | undefined
): chosen is readonly [string, ...string[]] {
  return chosen !== undefined && chosen.length > 0;
}

export function inFieldFilter(
  row: InboxListRow,
  field: InboxFilterField,
  chosen: readonly string[] | undefined,
  viewer: string
): boolean {
  return !fieldNarrows(chosen) || chosen.includes(dimensionValue(row, field, viewer));
}
