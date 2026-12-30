import { useMemo } from "react";
import type { PriorityRow } from "../../api/types";
import type { IssueStatus } from "../project/board-model";
import { ageOf, AGES as ISSUE_AGES, runningIssueStatuses } from "../project/issues-table-model";
import {
  columnsById,
  phoneHidden,
  type TableColumn,
  tableLayout,
  withFunnelRoom,
} from "./priority-table-model";

const WAITING_STATUSES: readonly IssueStatus[] = ["todo", "triage"];
export const BACKLOG_STATUSES: readonly IssueStatus[] = ["backlog", "icebox"];

export const NEVER_MOVED = "Never";

export interface PriorityItem {
  readonly priority: PriorityRow;
  readonly place: number;
  readonly order: string;
  readonly inFlight: number;
  readonly waiting: number;
  readonly backlog: number;
  readonly closed: number;
  readonly newest: string | null;
}

export const orderLabel = (index: number): string => `#${index + 1}`;

export function priorityName(
  id: string,
  place: number | undefined,
  title: string | undefined
): string {
  const label = place === undefined ? id : orderLabel(place - 1);
  return title === undefined ? label : `${label} ${title}`;
}

export function usePriorityTitles(
  rows: readonly PriorityRow[] | null | undefined
): ReadonlyMap<string, string> {
  return useMemo(() => new Map((rows ?? []).map((row) => [row.id, row.title])), [rows]);
}

const countOf = (by: PriorityRow["work"]["by_status"], statuses: readonly string[]): number =>
  statuses.reduce((total, status) => total + (by?.[status] ?? 0), 0);

export function buildPriorityItems(rows: readonly PriorityRow[]): PriorityItem[] {
  return rows.map((priority, index) => ({
    priority,
    place: index + 1,
    order: orderLabel(index),
    inFlight: countOf(priority.work.by_status, runningIssueStatuses),
    waiting: countOf(priority.work.by_status, WAITING_STATUSES),
    backlog: countOf(priority.work.by_status, BACKLOG_STATUSES),
    closed: priority.work.closed_last_7_days,
    newest: priority.work.newest_event_at,
  }));
}

export function rankMove(
  order: readonly string[],
  moved: string,
  onto: string
): { before?: string; after?: string } | undefined {
  const from = order.indexOf(moved);
  const to = order.indexOf(onto);
  if (from === -1 || to === -1 || from === to) return undefined;
  return from > to ? { before: onto } : { after: onto };
}

const newestBucket = (at: string | null): string => (at === null ? NEVER_MOVED : ageOf(at));

const AGES = [...ISSUE_AGES, NEVER_MOVED];

export function matchesPrioritySearch(item: PriorityItem, search: string): boolean {
  const words = search.trim().toLowerCase();
  if (words === "") return true;
  return `${item.priority.title} ${item.priority.owner}`.toLowerCase().includes(words);
}

export const ownerOf = (item: PriorityItem): string =>
  item.priority.owner.trim() === "" ? "No owner" : item.priority.owner.trim();

const COUNT = { size: 76, min: 76, numeric: true } as const;

export const PRIORITY_COLUMNS: readonly TableColumn<PriorityItem>[] = [
  { id: "order", header: "#", size: 76, min: 76, pinned: true, text: (item) => item.order },
  {
    id: "title",
    header: "Priority",
    size: 420,
    min: 180,
    pinned: true,
    text: (item) => `${item.priority.title} ${item.priority.description}`,
  },
  {
    id: "owner",
    header: "Owner",
    size: 112,
    min: 108,
    values: (item) => [ownerOf(item)],
    group: ownerOf,
  },
  { id: "in-flight", header: "Active", ...COUNT },
  { id: "waiting", header: "Triage, Todo", ...COUNT },
  { id: "backlog", header: "Backlog, icebox", ...COUNT },
  { id: "closed", header: "Closed, 7 days", ...COUNT, hidden: true },
  {
    id: "newest",
    header: "Newest event",
    size: 104,
    min: 104,
    wrap: true,
    values: (item) => [newestBucket(item.newest)],
    group: (item) => newestBucket(item.newest),
    order: AGES,
    always: AGES,
  },
];

export const PRIORITY_COLUMNS_BY_ID = columnsById(PRIORITY_COLUMNS);

export const PRIORITY_ROW_ATTRIBUTE = "data-priority-row";
export const PRIORITY_GROUP_ATTRIBUTE = "data-priority-group";
export const PRIORITY_LINK_ATTRIBUTE = "data-priority-link";

const layoutOf = (columns: readonly TableColumn<PriorityItem>[]) => ({
  ...tableLayout(columns, "title", PRIORITY_ROW_ATTRIBUTE),
  fills: "title",
});

export const PRIORITY_LAYOUT = layoutOf(PRIORITY_COLUMNS);
export const PRIORITY_WIDE_TOUCH_LAYOUT = layoutOf(withFunnelRoom(PRIORITY_COLUMNS));
export const PRIORITY_PHONE_HIDDEN = phoneHidden(PRIORITY_COLUMNS);
export const PRIORITY_SORTING = [{ id: "order", desc: false }];
