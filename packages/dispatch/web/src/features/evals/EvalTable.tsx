import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
import { type KeyboardEvent, type ReactNode, useCallback, useMemo, useRef, useState } from "react";

import {
  cellContent,
  DataTable,
  type DataTableModel,
  type DataTableNames,
  type DataTableProps,
  type Noun,
  type PlainLayout,
  useDataTable,
} from "../../components/DataTable";
import { type LayoutColumns, useTableLayout } from "../../components/table-layout";
import { surfaceMutedHoverBg } from "../../theme/classes";
import { focusVisibleRing, surfaceMutedBg } from "../../theme/shell-classes";
import { ALL_ROWS } from "../project/issues-table-model";
import type { ChartValue, ValueState } from "./chart-model";

const NO_COUNTS: ReadonlyMap<string, number> = new Map();
const NO_SORTING: SortingState = [];
/** A plain table has no filter to open (`DataTable`'s `plain`). */
const NO_FILTER_OPENS = (): void => undefined;

/** The attribute each row of a table of the Evals tab carries its id in: never the issue tables'
 *  `data-issue-row`, since the tab lists no issues (spec R8). */
export const EVAL_ROW = "data-row";

/** What a table of the tab calls the groups of its rows (`RowNoun`): none of its tables groups its
 *  rows or draws a pager, which alone counts in this word and in its lines', and its lines are its
 *  rows. */
const NO_GROUPS: Noun = { one: "group", many: "groups" };

/** How a table's cells are set: a chart's numbers, right-aligned after the row's label, or a
 *  list's words, each left-aligned on one line. */
const CELLS = {
  numbers: "px-2 text-right tabular-nums first:text-left",
  text: "truncate px-2 text-left",
} as const;

/** The keys that move between a table's rows, each to the row it reaches from `index` of
 *  `count`. */
const ROW_MOVES: Readonly<Record<string, (index: number, count: number) => number>> = {
  ArrowDown: (index, count) => Math.min(index + 1, count - 1),
  ArrowUp: (index) => Math.max(index - 1, 0),
  End: (_index, count) => count - 1,
  Home: () => 0,
};

/** The ids of `columns`' own columns, a column group's in its place. */
function leafIds<Row>(columns: readonly ColumnDef<Row>[]): string[] {
  return columns.flatMap((column) =>
    "columns" in column && column.columns !== undefined
      ? leafIds(column.columns)
      : column.id === undefined
        ? []
        : [column.id]
  );
}

/**
 * The core's model of a table of the Evals tab (`components/DataTable.tsx`, plan D5), for rows that
 * are no issues: its view kept here - its sort, from `initialSorting`, its filters, and every row on
 * one page - and the layout of its columns under `layoutKey`; every row drawn, and none of the
 * issue tables' row keys bound.
 */
function useEvalTableModel<Row>({
  columns,
  getRowId,
  initialSorting,
  layoutKey,
  rowAttribute,
  rows,
}: {
  columns: ColumnDef<Row>[];
  getRowId: (row: Row) => string;
  initialSorting: SortingState;
  layoutKey: string;
  /** The attribute each drawn row carries its id in. */
  rowAttribute: string;
  rows: Row[];
}): DataTableModel<Row> {
  const layoutColumns = useMemo(
    (): LayoutColumns => ({ ids: leafIds(columns), rowAttribute }),
    [columns, rowAttribute]
  );
  // The table groups no rows and binds no key (`DataTableNames.keymap`), so no line carries its
  // group or its link attribute.
  const names = useMemo(
    (): DataTableNames => ({
      groupAttribute: "data-row-group",
      linkAttribute: "data-row-open",
      rowAttribute,
    }),
    [rowAttribute]
  );
  const [sorting, setSorting] = useState<SortingState>(initialSorting);
  const [grouping, setGrouping] = useState<GroupingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: ALL_ROWS,
  });
  const layout = useTableLayout(layoutKey, layoutColumns);
  const state = { columnFilters, globalFilter, grouping, pagination, sorting };
  return useDataTable<Row>({
    columns,
    getRowId,
    layout,
    names,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows,
    state,
    viewKey: JSON.stringify(sorting),
    virtual: false,
  });
}

/** One value of a chart's table, named in the DOM as the graph names the value it draws (its
 *  chart, range, series, statistic and place, and its value where it holds one), in the colour
 *  `toneOf` gives its state; nothing where there is no value. */
export function TableValue(props: {
  readonly chart: string;
  readonly range: string;
  readonly series: string;
  readonly statistic: string;
  readonly toneOf: (state: ValueState) => string;
  readonly value: ChartValue | undefined;
  readonly x: string;
}): ReactNode {
  const { value } = props;
  if (value === undefined) return null;
  return (
    <span
      className={props.toneOf(value.state)}
      data-chart={props.chart}
      data-range={props.range}
      data-series={props.series}
      data-statistic={props.statistic}
      data-value={value.value === null ? undefined : String(value.value)}
      data-x={props.x}
    >
      {value.label}
    </span>
  );
}

/**
 * A table of the Evals tab, a chart's or a list's: the one table core (`components/DataTable.tsx`,
 * plan D5) for rows that are no issues. It draws every row, in a box as tall as its rows, on one
 * page with no pager, and binds none of the issue tables' row keys; each row carries `data-row`.
 * The reader sorts, filters and lays out its columns as in any table of the core. Its rows are
 * drawn once for each `rows` (a caller keeps one array for each answer), each way the reader
 * orders, filters and lays them out, and each row open (`select`'s `selectedId`): a render for
 * anything else, its box or a header measured, a frame of another view or a caller's new `select`
 * handler, draws none of them again (dispatch://INFRA-2918).
 *
 * A table whose rows open something (`select`) is one keyboard stop: arrow up and down move
 * between its rows, Home and End jump to the ends, and a click or Enter on a row opens it.
 */
export function EvalTable<Row>({
  cells = "numbers",
  columns,
  empty,
  getRowId,
  initialSorting = NO_SORTING,
  label,
  layoutKey,
  noun,
  rows,
  scrollTestId,
  select,
}: {
  /** How its cells are set: numbers (the default) or words. */
  cells?: keyof typeof CELLS;
  columns: ColumnDef<Row>[];
  /** What the table says with no row. */
  empty: string;
  getRowId: (row: Row) => string;
  /** The order the rows are drawn in until the reader sorts them; none, the order given. */
  initialSorting?: SortingState;
  /** The table's accessible name. */
  label: string;
  /** Where the reader's widths, order and visibility of its columns are kept. */
  layoutKey: string;
  /** What one row is, singular and plural, which a header's filter counts in. */
  noun: Noun;
  rows: Row[];
  scrollTestId: string;
  /** What a row opens, and the row open now, which it draws as selected. */
  select?: { readonly onSelect: (row: Row) => void; readonly selectedId: string | undefined };
}): ReactNode {
  const table = useEvalTableModel({
    columns,
    getRowId,
    initialSorting,
    layoutKey,
    rowAttribute: EVAL_ROW,
    rows,
  });
  const [openFilter, setOpenFilter] = useState<string>();
  // The row the keyboard is on: the one row in the tab order of a table whose rows open.
  const [focusId, setFocusId] = useState<string>();
  const drawn = table.displayRows;
  const tabStop = drawn.some((entry) => entry.row.id === focusId) ? focusId : drawn[0]?.row.id;
  // Read when a row is opened, so a caller that hands a new `select` each render with the same
  // row open draws no row again.
  const onSelect = useRef(select?.onSelect);
  onSelect.current = select?.onSelect;
  const selectable = select !== undefined;
  const selectedId = select?.selectedId;
  const renderRow = useCallback<DataTableProps<Row>["renderRow"]>(
    ({ index, measure, row }) => {
      // Moves the keyboard from the row `event` is on to the row its key reaches, every row
      // being drawn.
      const moveFocus = (event: KeyboardEvent<HTMLTableRowElement>) => {
        const move = ROW_MOVES[event.key];
        const body = event.currentTarget.parentElement;
        if (move === undefined || body === null) return false;
        const lines = [...body.children].filter(
          (line): line is HTMLElement => line instanceof HTMLElement && line.hasAttribute(EVAL_ROW)
        );
        const next = lines[move(lines.indexOf(event.currentTarget), lines.length)];
        if (next === undefined) return false;
        next.focus();
        setFocusId(next.getAttribute(EVAL_ROW) ?? undefined);
        return true;
      };
      return (
        <tr
          aria-selected={selectable ? row.id === selectedId : undefined}
          className={
            selectable
              ? `h-7 cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing} ${row.id === selectedId ? surfaceMutedBg : surfaceMutedHoverBg}`
              : "h-7"
          }
          data-index={index}
          data-row={row.id}
          key={row.id}
          onClick={
            selectable
              ? () => {
                  setFocusId(row.id);
                  onSelect.current?.(row.original);
                }
              : undefined
          }
          onKeyDown={
            selectable
              ? (event) => {
                  if (moveFocus(event)) {
                    event.preventDefault();
                    return;
                  }
                  // Only the row itself: Enter on a link or a button in it is that control's.
                  if (event.key === "Enter" && event.target === event.currentTarget) {
                    onSelect.current?.(row.original);
                  }
                }
              : undefined
          }
          ref={measure}
          tabIndex={selectable ? (row.id === tabStop ? 0 : -1) : undefined}
        >
          {row.getVisibleCells().map((cell) => (
            <td className={CELLS[cells]} key={cell.id}>
              {cellContent(cell)}
            </td>
          ))}
        </tr>
      );
    },
    [cells, selectable, selectedId, tabStop]
  );
  return (
    <DataTable
      empty={empty}
      filterCounts={NO_COUNTS}
      label={label}
      model={table}
      noun={{ ...noun, group: NO_GROUPS, line: noun }}
      onOpenFilterChange={setOpenFilter}
      openFilter={openFilter}
      renderGroup={renderNoGroup}
      renderRow={renderRow}
      scrollTestId={scrollTestId}
    />
  );
}

/**
 * A chart's own table on the Evals tab, where the eval platform draws the chart as a table: a
 * `grid`'s table form, a facet `bar`'s, a `text`'s (plan D10). It is the one table core drawn plain
 * (`DataTable`'s `plain`), as the platform draws its table: the columns as wide as what they hold,
 * each header its column's name alone with no sort, filter, resize edge or drag, and no box drawn
 * around it; every row on one page, in a box as tall as its rows, with no pager and none of the
 * issue tables' row keys. The caller draws each row, its cells in its headers' order, carrying
 * its id in `rowAttribute`.
 */
export function PlainEvalTable<Row>({
  columns,
  empty,
  getRowId,
  label,
  layoutKey,
  marks,
  noun,
  plain,
  renderRow,
  rowAttribute,
  rows,
  scrollTestId,
}: {
  columns: ColumnDef<Row>[];
  /** What the table says with no row. */
  empty: string;
  getRowId: (row: Row) => string;
  /** The table's accessible name, where the platform's own table has one. */
  label: string | undefined;
  /** Where the layout of its columns is kept. */
  layoutKey: string;
  /** The `data-*` marks its `<table>` carries, which its readers find it by. */
  marks?: DataTableProps<Row>["marks"];
  /** What one row is, singular and plural. */
  noun: Noun;
  /** How wide it is, and the share of it each column given one takes. */
  plain: PlainLayout;
  renderRow: DataTableProps<Row>["renderRow"];
  rowAttribute: string;
  rows: Row[];
  scrollTestId: string;
}): ReactNode {
  const table = useEvalTableModel({
    columns,
    getRowId,
    initialSorting: NO_SORTING,
    layoutKey,
    rowAttribute,
    rows,
  });
  return (
    <DataTable
      empty={empty}
      filterCounts={NO_COUNTS}
      label={label}
      marks={marks}
      model={table}
      noun={{ ...noun, group: NO_GROUPS, line: noun }}
      onOpenFilterChange={NO_FILTER_OPENS}
      openFilter={undefined}
      plain={plain}
      renderGroup={renderNoGroup}
      renderRow={renderRow}
      scrollTestId={scrollTestId}
    />
  );
}

/** A table of the Evals tab groups no rows, so it draws no group's heading. */
function renderNoGroup(): ReactNode {
  return null;
}
