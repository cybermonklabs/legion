import type {
  Column,
  ColumnDef,
  ColumnFiltersState,
  FilterFn,
  OnChangeFn,
  RowData,
  SortingState,
  Table,
  TableOptions,
} from "@tanstack/react-table";
import { useState } from "react";

import { createTable, getCoreRowModel, getFilteredRowModel, getSortedRowModel } from "./DataTable";
import type { MarkdownTableRow, ParsedMarkdownTable } from "./markdown-table-cells";
import type { MarkdownTableViewState } from "./markdown-table-state";

/**
 * The lazy model of a Markdown table's frame: a TanStack table over
 * the table's rows, built through `DataTable.tsx`'s seam, the one place the library is imported
 * as a value. A frame builds it only while its view is active or **Search and filter** is open,
 * in the part of the frame it mounts only then (`MarkdownTableFrame.tsx`), so a page of tables at
 * rest builds none and a resize builds none.
 */

/** A column with this many different values or fewer takes a list filter; one with more takes a
 *  text filter. */
export const LIST_FILTER_LIMIT = 20;

/** One collator for every sort: numbers in a text read as numbers, and case is not read. */
const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

/** Sets a headless table's options as `useReactTable` sets them at each render: `options` over
 *  the ones it had, and `options.state` over the table's initial state. */
function setHeadlessTableOptions<TData extends RowData>(
  table: Table<TData>,
  options: TableOptions<TData>
): void {
  table.setOptions((previous) => ({
    ...previous,
    ...options,
    state: { ...table.initialState, ...options.state },
  }));
}

/** Creates a headless TanStack table instance outside React hooks, as this model builds one,
 *  initializing its default state slices before applying `options.state`; the factory comes
 *  through `DataTable.tsx`, the web app's one value-import seam for `@tanstack/react-table`. */
export function createHeadlessTable<TData extends RowData>(
  options: TableOptions<TData>
): Table<TData> {
  const table = createTable<TData>({
    onStateChange: () => {},
    renderFallbackValue: null,
    state: {},
    ...options,
  });
  setHeadlessTableOptions(table, options);
  return table;
}

/** A body row as the model holds it: its cells, and the same cells in lower case for the search
 *  and the text filters. */
export interface MarkdownTableModelRow extends MarkdownTableRow {
  readonly lower: readonly string[];
}

/** What a frame reads of its model. */
export interface MarkdownTableModel {
  readonly table: Table<MarkdownTableModelRow>;
  /** Each column of `table`, by its key in the view. */
  readonly columns: ReadonlyMap<string, Column<MarkdownTableModelRow, unknown>>;
  /** The body rows' indexes, in the order they show: filtered by the search and the filters,
   *  then sorted. */
  readonly order: readonly number[];
  /** How many of the table's rows hold each value of each column, by the column's key, over
   *  every row of the table whatever the search and the filters keep. An empty cell is no value. */
  readonly counts: ReadonlyMap<string, ReadonlyMap<string, number>>;
}

/** What a model reads at each draw of its frame. */
export interface MarkdownTableModelInput {
  readonly parsed: ParsedMarkdownTable;
  readonly view: MarkdownTableViewState;
  /** Takes the filters a column filter set (`ColumnFilter`), every one of them by its column's
   *  key, into the view. */
  readonly onFiltersChange: (filters: MarkdownTableViewState["filters"]) => void;
}

let modelsBuilt = 0;

/** How many models this page has built, for the test that holds a frame at rest to building
 *  none. It counts on across frames and rows: a reader takes the difference. */
export function markdownTableModelsBuilt(): number {
  return modelsBuilt;
}

/** The search: a row stays when each word typed, case ignored, is in some cell of it. The
 *  words are split once per search (`resolveFilterValue`), not once per row. */
const searchRows: FilterFn<MarkdownTableModelRow> = (row, _column, words: readonly string[]) =>
  words.every((word) => row.original.lower.some((cell) => cell.includes(word)));
searchRows.resolveFilterValue = (search: string) =>
  search.toLowerCase().split(/\s+/).filter(Boolean);

/** How many different values each column holds, by its key, over every row (`counts`). */
function countValues(parsed: ParsedMarkdownTable): Map<string, Map<string, number>> {
  const counts = new Map<string, Map<string, number>>();
  parsed.columns.forEach((column, index) => {
    const values = new Map<string, number>();
    for (const row of parsed.rows) {
      const value = row.cells[index] ?? "";
      if (value !== "") values.set(value, (values.get(value) ?? 0) + 1);
    }
    counts.set(column.key, values);
  });
  return counts;
}

/** The id TanStack knows the column at `index` by: its place, never its key. TanStack keeps a
 *  row's values and what each filter made of it in plain objects by the column's id, where a
 *  key - a header's words - such as `hasOwnProperty` or `__proto__` would read or overwrite a
 *  member of `Object.prototype`. */
function columnId(index: number): string {
  return String(index);
}

/**
 * The columns of the model: each sorts its cells by `collator`, an empty cell `undefined` and last
 * in both directions, and filters by a list of values or by a text. A filter that is on keeps the
 * kind it was made with, a list (an array of values) or a text, while a peer's change moves its
 * column across `LIST_FILTER_LIMIT`; a column whose filter is off takes the kind its number of
 * values gives.
 */
function columnsOf(
  parsed: ParsedMarkdownTable,
  textFilters: readonly boolean[]
): ColumnDef<MarkdownTableModelRow, string | undefined>[] {
  return parsed.columns.map((column, index) => {
    const text = textFilters[index] === true;
    const filterFn: FilterFn<MarkdownTableModelRow> = text
      ? (row, _id, typed: string) =>
          (row.original.lower[index] ?? "").includes(String(typed).toLowerCase())
      : (row, _id, picks: readonly string[]) => picks.includes(row.original.cells[index] ?? "");
    return {
      accessorFn: (row) => (row.cells[index] === "" ? undefined : row.cells[index]),
      // The search reads every cell of a row (`searchRows`), so one column carries it.
      enableGlobalFilter: index === 0,
      filterFn,
      header: column.label,
      id: columnId(index),
      meta: text ? { text: true } : undefined,
      sortingFn: (one, other, id) =>
        collator.compare(one.getValue<string>(id), other.getValue<string>(id)),
      sortUndefined: "last",
    };
  });
}

/**
 * Builds one model, counted (`markdownTableModelsBuilt`), and answers the function a frame calls
 * at each draw with what it reads now: the same TanStack table each time, its options set to the
 * table's rows and the reader's view, as `useReactTable` sets them.
 */
export function createMarkdownTableModel(): (input: MarkdownTableModelInput) => MarkdownTableModel {
  modelsBuilt += 1;
  const rowModels = {
    getCoreRowModel: getCoreRowModel<MarkdownTableModelRow>(),
    getFilteredRowModel: getFilteredRowModel<MarkdownTableModelRow>(),
    getSortedRowModel: getSortedRowModel<MarkdownTableModelRow>(),
  };
  let table: Table<MarkdownTableModelRow> | undefined;
  let readFrom: ParsedMarkdownTable | undefined;
  let data: MarkdownTableModelRow[] = [];
  let counts = new Map<string, Map<string, number>>();
  /** Each column's key, by its place: the key of the column TanStack knows by `columnId`. */
  let keys: readonly string[] = [];
  let kinds = "";
  let columns: ColumnDef<MarkdownTableModelRow, string | undefined>[] = [];
  let byKey: ReadonlyMap<string, Column<MarkdownTableModelRow, unknown>> = new Map();
  let changeFilters: MarkdownTableModelInput["onFiltersChange"] = () => {};
  let filtersNow: MarkdownTableViewState["filters"] = new Map();
  let shown: readonly number[] = [];
  // The view's sort and filters the TanStack state was last built from, and that state: the same
  // arrays while neither moved, so the row models, which TanStack keeps by the identity of what
  // they read, are not built again at a draw that changed neither - a pointer move of a resize.
  let sortRead: MarkdownTableViewState["sort"] = null;
  let filtersRead: MarkdownTableViewState["filters"] = new Map();
  let sorting: SortingState = [];
  let columnFilters: ColumnFiltersState = [];

  const onColumnFiltersChange: OnChangeFn<ColumnFiltersState> = (update) => {
    const before = table?.getState().columnFilters ?? [];
    const after = typeof update === "function" ? update(before) : update;
    // A filter on a column the table no longer has stays the view's, as the model never saw it.
    const filters = new Map([...filtersNow].filter(([key]) => !keys.includes(key)));
    for (const { id, value } of after) {
      const key = keys[Number(id)];
      if (key !== undefined) filters.set(key, value as readonly string[] | string);
    }
    changeFilters(filters);
  };

  return ({ onFiltersChange, parsed, view }) => {
    changeFilters = onFiltersChange;
    filtersNow = view.filters;
    const reread = parsed !== readFrom;
    if (reread) {
      data = parsed.rows.map((row) => ({
        ...row,
        lower: row.cells.map((cell) => cell.toLowerCase()),
      }));
      counts = countValues(parsed);
      keys = parsed.columns.map((column) => column.key);
    }
    const textFilters = keys.map((key) => {
      const filter = view.filters.get(key);
      return filter === undefined
        ? (counts.get(key)?.size ?? 0) > LIST_FILTER_LIMIT
        : typeof filter === "string";
    });
    const kindsNow = textFilters.map((text) => (text ? "t" : "l")).join("");
    const rebuilt = reread || kindsNow !== kinds;
    if (rebuilt) columns = columnsOf(parsed, textFilters);
    readFrom = parsed;
    kinds = kindsNow;

    // The view's sort and filters on a column the table no longer has are left out: TanStack
    // reports each such id as an error.
    if (reread || view.sort !== sortRead) {
      const { sort } = view;
      const at = sort === null ? -1 : keys.indexOf(sort.column);
      sorting = sort === null || at === -1 ? [] : [{ desc: sort.desc, id: columnId(at) }];
      sortRead = sort;
    }
    if (rebuilt || view.filters !== filtersRead) {
      columnFilters = keys.flatMap((key, index) => {
        const value = view.filters.get(key);
        return value === undefined ? [] : [{ id: columnId(index), value }];
      });
      filtersRead = view.filters;
    }
    const options: TableOptions<MarkdownTableModelRow> = {
      ...rowModels,
      columns,
      data,
      // Only the first column carries the search (`enableGlobalFilter`); TanStack's own test
      // would leave a column whose first cell is empty out of it.
      getColumnCanGlobalFilter: () => true,
      globalFilterFn: searchRows,
      onColumnFiltersChange,
      state: { columnFilters, globalFilter: view.search, sorting },
    };
    if (table === undefined) {
      table = createHeadlessTable(options);
    } else {
      setHeadlessTableOptions(table, options);
    }
    if (rebuilt) {
      byKey = new Map(table.getAllLeafColumns().map((column, index) => [keys[index], column]));
    }

    const rows = table.getRowModel().rows;
    const order = rows.map((row) => row.original.index);
    // TanStack's `sortUndefined: "last"` answers that the first of two empty cells goes after the
    // second, whichever comes first, so the empty cells it puts last are put back in the order of
    // the document, as every other tie is.
    const sorted = sorting[0];
    if (sorted !== undefined) {
      const firstEmpty = rows.findIndex((row) => row.getValue(sorted.id) === undefined);
      if (firstEmpty !== -1) {
        const empties = order.slice(firstEmpty).sort((one, other) => one - other);
        order.splice(firstEmpty, empties.length, ...empties);
      }
    }
    // The same rows in the same order of the same reading keep the array they had, so a frame
    // shows its rows again only when what shows changed or the table was read again.
    if (reread || order.length !== shown.length || order.some((index, at) => shown[at] !== index)) {
      shown = order;
    }
    return { columns: byKey, counts, order: shown, table };
  };
}

/** The model of a frame whose view is active or open: built at the first draw of the component
 *  that calls it, and read again at each draw. */
export function useMarkdownTableModel(input: MarkdownTableModelInput): MarkdownTableModel {
  const [model] = useState(createMarkdownTableModel);
  return model(input);
}
