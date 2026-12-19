import type { ColumnDef, FilterFn } from "@tanstack/react-table";

import { issueNumber } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import { issuePriority } from "../issue/issue-priority";
import { type IssueStatus, issueStatuses } from "./board-model";
import {
  COLUMNS,
  type ColumnId,
  type ColumnSpec,
  createdAt,
  type Item,
  matchesFilters,
  matchesSearch,
} from "./issues-table-model";

const inPicks: FilterFn<Item> = (row, id, value: string[]) =>
  matchesFilters(row.original, [{ id, value }]);

export const issueTableSearch: FilterFn<Item> = (row, _id, query: string) =>
  matchesSearch(row.original, query);

/** Values and ordering only. Neither the early projection nor these definitions draw cells. */
const readings: Record<ColumnId, Partial<ColumnDef<Item>>> = {
  select: {},
  priority: {
    accessorFn: (item) => issuePriority(item.issue).level ?? undefined,
    sortUndefined: "last",
    sortDescFirst: false,
  },
  queue: { accessorFn: (item) => item.queue, sortUndefined: "last", sortDescFirst: false },
  key: {
    accessorFn: (item) => item.issue.key,
    sortingFn: (a, b) =>
      Number(issueNumber(a.original.issue.key)) - Number(issueNumber(b.original.issue.key)),
  },
  title: { accessorFn: (item) => item.issue.title },
  status: {
    accessorFn: (item) => item.issue.status,
    sortingFn: (a, b) =>
      issueStatuses.indexOf(a.original.issue.status as IssueStatus) -
      issueStatuses.indexOf(b.original.issue.status as IssueStatus),
  },
  epic: { accessorFn: (item) => item.epic },
  assignee: { accessorFn: (item) => item.issue.assignee ?? "Unassigned" },
  author: { accessorFn: (item) => item.author },
  labels: { accessorFn: (item) => (item.issue.labels ?? []).join(", ") },
  claim: { accessorFn: (item) => item.claimedBy },
  asks: { accessorFn: (item) => item.issue.open_asks, sortDescFirst: true },
  // A previous server can omit created_at. Keep that row last in either sort direction.
  created: {
    accessorFn: (item) => createdAt(item.issue),
    sortUndefined: "last",
    sortingFn: (a, b) =>
      compareTimestamps(a.original.issue.created_at, b.original.issue.created_at),
  },
  updated: {
    accessorFn: (item) => item.issue.updated_at,
    sortingFn: (a, b) =>
      compareTimestamps(a.original.issue.updated_at, b.original.issue.updated_at),
  },
};

/** One registered column's data contract, used by the rendered table and its early projection. */
export function issueColumnReads(column: ColumnSpec): ColumnDef<Item> {
  const picks = column.filter?.kind === "picks" ? column.filter : undefined;
  return {
    ...readings[column.id],
    id: column.id,
    enableSorting: column.sortable !== false,
    enableColumnFilter: column.filter !== undefined,
    enableGrouping: picks?.group !== undefined,
    ...(picks?.group === undefined ? {} : { getGroupingValue: picks.group }),
    ...(column.filter === undefined ? {} : { filterFn: picks ? inPicks : "includesString" }),
  };
}

export const ISSUE_MODEL_COLUMNS = COLUMNS.map(issueColumnReads);
