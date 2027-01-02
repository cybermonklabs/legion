import type { ColumnDef, ColumnFiltersState, FilterFn, Table } from "@tanstack/react-table";
import { useMemo, useState } from "react";
import {
  getCoreRowModel,
  getFilteredRowModel,
  getSortedRowModel,
  useReactTable,
} from "./DataTable";
import type { MarkdownTableView } from "./markdown-table-state";

export interface MarkdownTableColumn {
  readonly key: string;
  readonly label: string;
}

export interface MarkdownTableRow {
  readonly index: number;
  readonly cells: readonly string[];
  readonly lower: readonly string[];
}

export interface MarkdownTableReading {
  readonly columns: readonly MarkdownTableColumn[];
  readonly rows: MarkdownTableRow[];
}

const LIST_LIMIT = 20;
const order = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

const searchRows: FilterFn<MarkdownTableRow> = (row, _id, words: readonly string[]) =>
  words.every((word) => row.original.lower.some((cell) => cell.includes(word)));
searchRows.resolveFilterValue = (search: string) =>
  search.toLowerCase().split(/\s+/).filter(Boolean);

function countsFor(reading: MarkdownTableReading): ReadonlyMap<string, number>[] {
  return reading.columns.map((_, index) => {
    const counts = new Map<string, number>();
    for (const row of reading.rows) {
      const cell = row.cells[index];
      if (cell !== "") counts.set(cell, (counts.get(cell) ?? 0) + 1);
    }
    return counts;
  });
}

export interface MarkdownTableModel {
  readonly table: Table<MarkdownTableRow>;
  readonly order: readonly number[];
  readonly counts: readonly ReadonlyMap<string, number>[];
}

let built = 0;

export function markdownTableModelsBuilt(): number {
  return built;
}

export function useMarkdownTableModel(
  reading: MarkdownTableReading,
  view: MarkdownTableView,
  onFilters: (filters: MarkdownTableView["filters"]) => void
): MarkdownTableModel {
  const [rowModels] = useState(() => {
    built += 1;
    return {
      getCoreRowModel: getCoreRowModel<MarkdownTableRow>(),
      getFilteredRowModel: getFilteredRowModel<MarkdownTableRow>(),
      getSortedRowModel: getSortedRowModel<MarkdownTableRow>(),
    };
  });
  const counts = useMemo(() => countsFor(reading), [reading]);
  const filterKinds = reading.columns
    .map(({ key }, index) => {
      const filter = view.filters.get(key);
      if (filter !== undefined) return typeof filter === "string" ? "t" : "l";
      return counts[index].size > LIST_LIMIT ? "t" : "l";
    })
    .join("");
  const columns = useMemo<ColumnDef<MarkdownTableRow, string | undefined>[]>(
    () =>
      reading.columns.map(({ label }, index) => {
        const text = filterKinds[index] === "t";
        const filterFn: FilterFn<MarkdownTableRow> = text
          ? (row, _id, search: string) => row.original.lower[index].includes(search.toLowerCase())
          : (row, _id, choices: readonly string[]) => choices.includes(row.original.cells[index]);
        return {
          accessorFn: (row) => row.cells[index] || undefined,
          enableGlobalFilter: index === 0,
          filterFn,
          header: label,
          id: String(index),
          meta: text ? { text: true } : undefined,
          sortingFn: (a, b, id) => order.compare(a.getValue<string>(id), b.getValue<string>(id)),
          sortUndefined: "last",
        };
      }),
    [filterKinds, reading]
  );
  const columnFilters: ColumnFiltersState = useMemo(
    () =>
      reading.columns.flatMap(({ key }, index) => {
        const value = view.filters.get(key);
        return value === undefined ? [] : [{ id: String(index), value }];
      }),
    [reading, view.filters]
  );
  const sort = view.sort;
  const sortedIndex =
    sort === null ? -1 : reading.columns.findIndex(({ key }) => key === sort.column);
  const sorting = useMemo(
    () =>
      sortedIndex === -1 || sort === null
        ? []
        : [{ desc: sort.descending, id: String(sortedIndex) }],
    [sort, sortedIndex]
  );
  const table = useReactTable({
    ...rowModels,
    columns,
    data: reading.rows,
    getColumnCanGlobalFilter: () => true,
    globalFilterFn: searchRows,
    onColumnFiltersChange(update) {
      const filters = typeof update === "function" ? update(columnFilters) : update;
      const next = new Map<string, string | readonly string[]>();
      for (const { id, value } of filters) {
        const column = reading.columns[Number(id)];
        if (
          column !== undefined &&
          (typeof value === "string" || Array.isArray(value)) &&
          value.length > 0
        ) {
          next.set(column.key, value);
        }
      }
      onFilters(next);
    },
    state: { columnFilters, globalFilter: view.search.trim(), sorting },
  });
  const shown = table.getRowModel().rows;
  const indexes = useMemo(() => {
    if (sortedIndex === -1) return shown.map(({ original }) => original.index);
    const kept: number[] = [];
    const empty: number[] = [];
    for (const { original } of shown) {
      (original.cells[sortedIndex] === "" ? empty : kept).push(original.index);
    }
    return kept.concat(empty.sort((a, b) => a - b));
  }, [shown, sortedIndex]);
  return { counts, order: indexes, table };
}
