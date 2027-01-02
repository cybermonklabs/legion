import type {
  ColumnDef,
  ColumnFiltersState,
  SortingState,
  VisibilityState,
} from "@tanstack/react-table";
import type { ReactNode } from "react";
import { type TableAddressGrammar, tableAddressGrammar } from "../lib/page-address";
import { PAGE_SIZES } from "./page-sizes";
import type { LayoutColumns } from "./table-layout";

export interface TableColumn<Row> {
  readonly id: string;
  readonly header: string;
  readonly size: number;
  readonly min: number;
  readonly leaves?: number;
  readonly pinned?: boolean;
  readonly hidden?: boolean;
  readonly numeric?: boolean;
  readonly wrap?: boolean;
  readonly text?: (row: Row) => string;
  readonly values?: (row: Row) => string[];
  readonly group?: (row: Row) => string;
  readonly order?: readonly string[];
  readonly show?: (value: string) => string;
  readonly always?: readonly string[];
}

export interface DrawnColumn<Row> extends TableColumn<Row> {
  readonly by?: (row: Row) => string | number;
  readonly cell: (row: Row) => ReactNode;
}

export const columnsById = <Row>(
  columns: readonly TableColumn<Row>[]
): ReadonlyMap<string, TableColumn<Row>> => new Map(columns.map((column) => [column.id, column]));

const hasFilter = <Row>(column: TableColumn<Row>): boolean =>
  column.text !== undefined || column.values !== undefined;

function matchesFilters<Row>(
  row: Row,
  columns: ReadonlyMap<string, TableColumn<Row>>,
  filters: ColumnFiltersState,
  except?: string
): boolean {
  return filters.every((filter) => {
    if (filter.id === except) return true;
    const column = columns.get(filter.id);
    if (column === undefined) return true;
    if (column.text !== undefined) {
      const typed = String(filter.value ?? "")
        .trim()
        .toLowerCase();
      return typed === "" || column.text(row).toLowerCase().includes(typed);
    }
    const picked = Array.isArray(filter.value) ? filter.value.map(String) : [];
    return picked.length === 0 || (column.values?.(row) ?? []).some((v) => picked.includes(v));
  });
}

export function facetCounts<Row>(
  rows: readonly Row[],
  columns: ReadonlyMap<string, TableColumn<Row>>,
  id: string,
  filters: ColumnFiltersState,
  search: string,
  matchesSearch: (row: Row, search: string) => boolean
): Map<string, number> {
  const counts = new Map<string, number>();
  const column = columns.get(id);
  if (column === undefined) return counts;
  for (const row of rows)
    if (matchesFilters(row, columns, filters, id) && matchesSearch(row, search))
      for (const value of new Set(column.values?.(row) ?? []))
        counts.set(value, (counts.get(value) ?? 0) + 1);
  return counts;
}

export function compareHeadings<Row>(
  columns: ReadonlyMap<string, TableColumn<Row>>,
  id: string,
  a: string,
  b: string
): number {
  const order = columns.get(id)?.order;
  if (order === undefined) return a.localeCompare(b, undefined, { numeric: true });
  const place = (value: string) => {
    const at = order.indexOf(value);
    return at === -1 ? order.length : at;
  };
  return place(a) - place(b);
}

export function headingOf<Row>(
  columns: ReadonlyMap<string, TableColumn<Row>>,
  id: string,
  row: Row
): string {
  return columns.get(id)?.group?.(row) ?? "";
}

export function tableLayout<Row>(
  columns: readonly TableColumn<Row>[],
  flexible: string,
  rowAttribute: string
): LayoutColumns {
  const pinned = columns.filter((column) => column.pinned).map(({ id }) => id);
  const minimums = Object.fromEntries(columns.map((column) => [column.id, column.min]));
  return {
    ids: columns.map((column) => column.id),
    rowAttribute,
    hiddenByDefault: Object.fromEntries(
      columns.filter((column) => column.hidden).map(({ id }) => [id, false])
    ),
    sizes: Object.fromEntries(columns.map((column) => [column.id, column.size])),
    minimums,
    yields: Object.fromEntries(
      columns.flatMap(({ id, leaves }) => (leaves === undefined ? [] : [[id, leaves]]))
    ),
    pins: {
      wide: { columns: pinned, share: 0.6 },
      phone: { columns: pinned, share: 1, widths: {}, flexibleMin: minimums[flexible] ?? 0 },
      flexible,
    },
  };
}

export function phoneHidden<Row>(columns: readonly TableColumn<Row>[]): VisibilityState {
  return Object.fromEntries(
    columns.filter((column) => !column.pinned).map(({ id }) => [id, false])
  );
}

export function columnDefs<Row>(
  columns: readonly DrawnColumn<Row>[],
  byId: ReadonlyMap<string, TableColumn<Row>>
): ColumnDef<Row>[] {
  return columns.map((column) => ({
    accessorFn: (row) => column.by?.(row) ?? "",
    cell: ({ row }) => column.cell(row.original),
    id: column.id,
    header: column.header,
    size: column.size,
    enableResizing: true,
    enableSorting: column.by !== undefined,
    enableColumnFilter: hasFilter(column),
    enableGrouping: column.group !== undefined,
    ...(column.group === undefined ? {} : { getGroupingValue: column.group }),
    filterFn: (row, id, value: unknown) =>
      matchesFilters(row.original, byId, [{ id, value }] as ColumnFiltersState),
    meta: {
      ...(column.text === undefined ? {} : { text: true }),
      ...(column.numeric === true ? { numeric: true } : {}),
      ...(column.wrap === true ? { wrap: true } : {}),
      ...(column.order === undefined ? {} : { order: column.order }),
      ...(column.show === undefined ? {} : { show: column.show }),
      ...(column.always === undefined ? {} : { always: column.always }),
    },
  }));
}

export interface ColumnsAddress {
  readonly pageSize?: number;
  readonly pageSizes?: readonly number[];
  readonly prefix?: string;
  readonly sorting: SortingState;
}

export function columnsAddress<Row>(
  columns: readonly TableColumn<Row>[],
  { pageSize = 50, pageSizes = PAGE_SIZES, prefix, sorting }: ColumnsAddress
): TableAddressGrammar {
  return tableAddressGrammar({
    columns: columns.map((column) => ({
      filter: column.text !== undefined ? "text" : hasFilter(column) ? "values" : "none",
      groups: column.group !== undefined,
      id: column.id,
    })),
    defaultSorting: sorting,
    pageSize,
    pageSizes,
    prefix,
  });
}
