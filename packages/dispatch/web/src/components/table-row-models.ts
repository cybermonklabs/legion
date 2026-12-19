import {
  type ColumnDef,
  createTable,
  type FilterFn,
  getCoreRowModel,
  getExpandedRowModel,
  getFilteredRowModel,
  getGroupedRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  type RowModel,
  type Table,
  type Row as TableRow,
} from "@tanstack/react-table";

import type { DataTableState, GroupOrder } from "./DataTable";

/**
 * The sorted rows, with the group headings put back in their column's order.
 *
 * TanStack groups first and sorts afterwards, and that sort carries the group rows with it: by
 * the sum of a numeric column, or by the first leaf's value. A group's place is its column's,
 * so the headings are re-ordered once the sort has run, leaving the rows inside each group in
 * the reader's sort. One function serves a table for its whole life — TanStack asks for this
 * model once and keeps it — so the grouping is read from the table's state at every call
 * rather than captured, and the answer is held until the sorted rows or the grouping change,
 * because the expanding and paging steps after it rebuild whenever this returns a new object.
 */
function sortedByGroup<Row>({ compare, heading }: GroupOrder<Row>) {
  return (instance: Table<Row>) => {
    const sorted = getSortedRowModel<Row>()(instance);
    let last: { from: RowModel<Row>; grouping: string; model: RowModel<Row> } | undefined;
    return () => {
      const model = sorted();
      const grouped = instance.getState().grouping[0];
      if (grouped === undefined) return model;
      if (last?.from === model && last.grouping === grouped) return last.model;
      const headingOf = (row: TableRow<Row>) =>
        row.getIsGrouped() ? String(row.groupingValue ?? "") : heading(grouped, row.original);
      const ordered = {
        ...model,
        rows: [...model.rows].sort((a, b) => compare(grouped, headingOf(a), headingOf(b))),
      };
      last = { from: model, grouping: grouped, model: ordered };
      return ordered;
    };
  };
}
/** The row pipeline shared by the mounted table and its early data projection. */
export function tableRowModels<Row>(groupOrder?: GroupOrder<Row>) {
  return {
    getCoreRowModel: getCoreRowModel<Row>(),
    getFilteredRowModel: getFilteredRowModel<Row>(),
    getSortedRowModel:
      groupOrder === undefined ? getSortedRowModel<Row>() : sortedByGroup(groupOrder),
    getGroupedRowModel: getGroupedRowModel<Row>(),
    getExpandedRowModel: getExpandedRowModel<Row>(),
    getPaginationRowModel: getPaginationRowModel<Row>(),
    paginateExpandedRows: true,
    groupedColumnMode: false as const,
    autoResetPageIndex: false,
    autoResetExpanded: false,
  };
}

/** Read-only initial table rows, with the mounted table's filtering, sorting, groups and page. */
export function initialTableRows<Row>({
  rows,
  columns,
  state,
  search,
  groupOrder,
  getRowId,
}: {
  readonly rows: Row[];
  readonly columns: ColumnDef<Row>[];
  readonly state: DataTableState;
  readonly search: { readonly column: string; readonly filterFn: FilterFn<Row> };
  readonly groupOrder?: GroupOrder<Row>;
  readonly getRowId: (row: Row) => string;
}): readonly TableRow<Row>[] {
  const table = createTable({
    data: rows,
    columns,
    state: { ...state, expanded: true },
    getRowId,
    globalFilterFn: search.filterFn,
    getColumnCanGlobalFilter: (column) => column.id === search.column,
    ...tableRowModels(groupOrder),
    onStateChange: () => {},
    renderFallbackValue: null,
  });
  return table.getRowModel().rows;
}
