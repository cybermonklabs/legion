import { INBOX_THREAD_TYPES } from "@legion/contracts/dispatch-api-constants";

import type { InboxThreadType } from "../../api/types";
import { ASK_URGENCIES_ASCENDING, URGENCY_LABELS } from "../../components/list/urgency-words";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxFilterField } from "../refs/page-routes";
import type { InboxDimension, InboxGroupBy, InboxSort } from "../refs/routes";
import { NO_FILTER_VALUE } from "../refs/routes";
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
    return rowType(row);
  }
  if (dimension === "project") {
    return rowProject(row) ?? NO_FILTER_VALUE;
  }
  return rowAssignee(row, viewer) ?? UNASSIGNED_FILTER_VALUE;
}

const TYPE_GROUP_LABELS: Record<InboxThreadType, string> = {
  agent: "Agent messages",
  approval: "Approvals",
  comment: "Comments",
  decision: "Decisions",
  message: "Messages",
  question: "Questions",
};

export const TYPE_LABELS: Record<InboxThreadType, string> = {
  agent: "Agent message",
  approval: "Approval",
  comment: "Comment",
  decision: "Decision",
  message: "Message",
  question: "Question",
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
  if (dimension === "type") return (INBOX_THREAD_TYPES as readonly string[]).indexOf(value);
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
  if (by === "type") return TYPE_GROUP_LABELS[key as keyof typeof TYPE_GROUP_LABELS];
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
