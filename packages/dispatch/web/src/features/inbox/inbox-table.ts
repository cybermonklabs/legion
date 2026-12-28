import { useDataTable } from "../../components/DataTable";
import type { InboxGroupBy, InboxSort } from "../refs/routes";
import {
  ALL_GROUP_KEY,
  bandKey,
  bandLabel,
  compareBands,
  compareRows,
  type GroupingContext,
  type InboxGroup,
} from "./grouping";
import { matchesInboxSearch } from "./inbox-search";
import { type InboxListRow, rowId } from "./list-row";

export function useInboxTable(
  rows: InboxListRow[],
  sort: InboxSort,
  by: InboxGroupBy,
  context: GroupingContext | undefined,
  done: boolean,
  words: readonly string[] = [],
  folded?: ReadonlySet<string>
) {
  const groupId = `group:${by}`;
  const table = useDataTable<InboxListRow>({
    rows,
    getRowId: rowId,
    columns: [
      {
        id: sort,
        accessorFn: rowId,
        sortUndefined: false,
        sortingFn: (a, b) => {
          if (!context) return 0;
          return a.getIsGrouped()
            ? compareBands(a.original, b.original, by, context)
            : compareRows(a.original, b.original, sort, context.viewer);
        },
      },
      {
        id: groupId,
        accessorFn: (row) => (context ? bandKey(row, by, context) : ALL_GROUP_KEY),
      },
    ],
    state: {
      grouping: done ? [] : [groupId],
      sorting: done ? [] : [{ id: sort, desc: false }],
      globalFilter: words.join(" "),
    },
    search: { column: sort, filterFn: (row) => matchesInboxSearch(row.original, words) },
    groupExpanded: (key) => !folded?.has(key),
  });
  const shown: InboxListRow[] = [];
  const bands: InboxGroup[] = [];
  const model = table.getSortedRowModel();
  if (done) {
    for (const row of model.rows) shown.push(row.original);
    if (context) bands.push({ key: ALL_GROUP_KEY, label: undefined, rows: shown });
  } else if (context) {
    for (const group of model.rows) {
      const key = String(group.groupingValue);
      const members = group.subRows.map((row) => row.original);
      bands.push({ key, label: bandLabel(by, key, group.original, context.titles), rows: members });
      for (const member of members) shown.push(member);
    }
  }
  // A pending write can retain a group after the new response stopped listing it.
  const expanded = (key: string) =>
    model.rowsById[`${groupId}:${key}`]?.getIsExpanded() ?? !folded?.has(key);
  return { bands, expanded, shown };
}
