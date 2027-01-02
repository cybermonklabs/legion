import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { UNASSIGNED_FILTER_VALUE } from "../../api/inbox-one-read";
import { carriesEveryLabel, labelKey } from "../../components/list/label-match";
import { ASK_URGENCIES_ASCENDING, URGENCY_LABELS } from "../../components/list/urgency-words";
import { ALL_GROUP_KEY } from "../../components/list-pane/list-types";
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
  rowLabels,
  rowLastActivityAt,
  rowPriority,
  rowProject,
  rowType,
  rowUrgency,
} from "./list-row";
import { INBOX_SECTIONS, type InboxSection, sectionOf } from "./sections";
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

export { ALL_GROUP_KEY };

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
  "check-in": "Check-ins",
  decision: "Decision",
  question: "Question",
  reply: "Threads",
};

export function dimensionValueLabel(dimension: InboxListField, value: string): string {
  if (dimension === "label") return value;
  if (value === NO_FILTER_VALUE) {
    if (dimension === "priority") return DISPATCH_NAMES.no_priority_level;
    if (dimension === "urgency") return "No urgency";
    return "No project";
  }
  if (value === UNASSIGNED_FILTER_VALUE) return "Unassigned";
  if (dimension === "urgency") return URGENCY_LABELS[value as keyof typeof URGENCY_LABELS] ?? value;
  if (dimension === "type") return TYPE_LABELS[value as keyof typeof TYPE_LABELS] ?? value;
  return value;
}

export const DIMENSION_LABELS: Record<InboxListField, string> = {
  assignee: "Assignee",
  label: "Labels",
  priority: DISPATCH_NAMES.priority_level,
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

export function sortRows(
  rows: readonly InboxListRow[],
  sort: InboxSort,
  viewer: string
): InboxListRow[] {
  return [...rows].sort((left, right) => {
    if (sort !== "newest") {
      const byField = compareValues(
        sort,
        dimensionValue(left, sort, viewer),
        dimensionValue(right, sort, viewer)
      );
      if (byField !== 0) return byField;
    }
    const byTime = compareTimestamps(rowLastActivityAt(right), rowLastActivityAt(left));
    return byTime !== 0 ? byTime : rowId(left).localeCompare(rowId(right));
  });
}

function deferred(row: InboxListRow, now: number): boolean {
  return row.kind === "ask" && isSnoozed(row.ask, now);
}

function bandLabel(
  by: InboxGroupBy,
  key: string,
  titles: Record<InboxSection, string>
): string | undefined {
  if (by === "none") return undefined;
  if (by === "waiting-on") return titles[key as InboxSection] ?? key;
  if (by === "type" && key !== "reply" && key !== "check-in") {
    return `${dimensionValueLabel(by, key)}s`;
  }
  return dimensionValueLabel(by, key);
}

export function group(
  rows: readonly InboxListRow[],
  by: InboxGroupBy,
  { now, titles, viewer }: GroupingContext
): InboxGroup[] {
  const later: InboxListRow[] = [];
  const bands = new Map<string, InboxListRow[]>();
  const band = (key: string): InboxListRow[] => {
    const existing = bands.get(key);
    if (existing !== undefined) return existing;
    const made: InboxListRow[] = [];
    bands.set(key, made);
    return made;
  };
  for (const row of rows) {
    if (deferred(row, now)) {
      later.push(row);
      continue;
    }
    if (by === "none") {
      band(ALL_GROUP_KEY).push(row);
    } else if (by === "waiting-on") {
      band(sectionOf(row, now) ?? NO_FILTER_VALUE).push(row);
    } else {
      band(dimensionValue(row, by, viewer)).push(row);
    }
  }
  const keys = [...bands.keys()];
  if (by === "waiting-on") {
    keys.sort(
      (left, right) =>
        (INBOX_SECTIONS as readonly string[]).indexOf(left) -
        (INBOX_SECTIONS as readonly string[]).indexOf(right)
    );
  } else if (by !== "none") {
    keys.sort((left, right) => compareValues(by, left, right));
  }
  const groups: InboxGroup[] = keys.map((key) => ({
    key,
    label: bandLabel(by, key, titles),
    rows: bands.get(key) ?? [],
  }));
  if (later.length > 0) {
    groups.push({ key: LATER_GROUP_KEY, label: titles.later, rows: later });
  }
  return groups;
}

export type InboxListField = InboxDimension | "label";

export function fieldKey(field: InboxListField, value: string): string {
  return field === "label" ? labelKey(value) : value;
}

export function fieldValues(
  row: InboxListRow,
  field: InboxListField,
  viewer: string
): readonly string[] {
  return field === "label" ? (rowLabels(row) ?? []) : [dimensionValue(row, field, viewer)];
}

function matchesPicks(
  field: InboxListField,
  values: readonly string[],
  chosen: readonly string[]
): boolean {
  return field === "label"
    ? carriesEveryLabel(values, chosen)
    : values.some((value) => chosen.includes(value));
}

export function filterCounts(
  rows: readonly InboxListRow[],
  field: InboxListField,
  matchesOtherFields: (row: InboxListRow) => boolean,
  viewer: string,
  chosen: readonly string[] = []
): ReadonlyMap<string, number> {
  const counts = new Map<string, number>();
  const count = (key: string) => counts.set(key, (counts.get(key) ?? 0) + 1);
  for (const row of rows) {
    if (!matchesOtherFields(row)) continue;
    const values = fieldValues(row, field, viewer);
    if (field === "label" && !matchesPicks(field, values, chosen)) continue;
    const keys = new Set(values.map((value) => fieldKey(field, value)));
    for (const key of keys) count(key);
    if (field === "assignee" && row.kind === "answered") {
      const waiting = answeredWaitingOn(row.answered) ?? UNASSIGNED_FILTER_VALUE;
      if (!keys.has(waiting)) count(waiting);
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
  return !fieldNarrows(chosen) || matchesPicks(field, fieldValues(row, field, viewer), chosen);
}
