import {
  type Cell,
  type Column,
  type ColumnDef,
  type ColumnFiltersState,
  type ColumnSizingState,
  defaultColumnSizing,
  type ExpandedState,
  type FilterFn,
  flexRender,
  functionalUpdate,
  type GroupingState,
  getCoreRowModel,
  getExpandedRowModel,
  getFilteredRowModel,
  getGroupedRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  type Header,
  type OnChangeFn,
  type PaginationState,
  type RowModel,
  type RowSelectionState,
  type SortingState,
  type Table,
  type Row as TableRow,
  useReactTable,
} from "@tanstack/react-table";
import { useVirtualizer, type Virtualizer } from "@tanstack/react-virtual";
import { Fragment, memo, type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { putTheBoxAt } from "../features/doc/readers-place";
import { ViewportAnchor } from "../features/shell/ViewportAnchor";
import { tableResizeActive, tableResizeHover, textMutedOnCanvas } from "../theme/classes";
import {
  borderDefault,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { ColumnFilter } from "./ColumnFilter";
import { CONTROL, type ControlSize } from "./control-names";
import { ARM_ON_PRESS, focusableIn, inSightNow, landNearest, useFocusPlace } from "./focus-place";
import { Pager, type PagerOptions } from "./Pager";
import { TruncatedText } from "./TruncatedText";
import { type FocusRow, type RowKeymap, useRowKeymap } from "./table-keys";
import { cellEdges, reorder, type TableLayoutModel } from "./table-layout";

/** TanStack's own renderer for a header or a cell, re-exported: the core is the one place the
 *  table library is imported as a value, and a page that draws its own rows needs this to turn
 *  a column's definition into what the row shows. */
export { flexRender };

const EMPTY_COUNTS: ReadonlyMap<string, number> = new Map();
const NO_SELECTION: RowSelectionState = {};
const NONE_UNLOADED: readonly string[] = [];

/** The width of the slot a sorted column's header draws its sort mark in, ▲ or ▼, beside its
 *  label. The column's minimum counts it while the table is sorted by the column
 *  (`TableLayoutModel.measureHeader`), so a sort never takes room from the label; an unsorted
 *  header draws no slot and its column keeps no room for a mark it does not draw. */
export const SORT_MARK_WIDTH = 10;

/** The attribute that marks an element as a container of its own for a component's focus
 *  hand-off (`useFocusPlace`) where the caller's row attribute names no row: a group's heading
 *  line (`DataTableGroupRow`), and each notice the project List draws above its table
 *  (`IssuesTable`). A control a commit takes out of one that stays hands the focus on inside it.
 *  A heading line that goes hands the focus to the heading line now at its place
 *  (`headingAtPlace`); a notice that goes walks the focus back over the main content from where it
 *  stood (`walkBackInRegion`). Only those hand-offs read it: the row keys and `ViewportAnchor` walk
 *  the caller's row attribute, and the selection selects leaf rows alone, so none of them takes a
 *  heading line for a row. */
export const HAND_OFF_CONTAINER_ATTRIBUTE = "data-hand-off-container";

/** The marker as props for such a container's element to spread where it is drawn:
 *  `<tr {...HAND_OFF_CONTAINER}>`. */
export const HAND_OFF_CONTAINER = { [HAND_OFF_CONTAINER_ATTRIBUTE]: "" } as const;

/** How a grouped table orders its group headings. */
export interface GroupOrder<Row> {
  /** The order of two headings of column `columnId`. */
  readonly compare: (columnId: string, a: string, b: string) => number;
  /** The heading `row` files under in column `columnId`. */
  readonly heading: (columnId: string, row: Row) => string;
}

/** What the reader is viewing: the part of TanStack's state the caller keeps, in the URL or
 *  wherever it likes, and hands back through the matching `on…Change`. */
export interface DataTableState {
  readonly sorting: SortingState;
  readonly grouping: GroupingState;
  readonly columnFilters: ColumnFiltersState;
  readonly globalFilter: string;
  readonly pagination: PaginationState;
}

/**
 * The caller's own words for what its table holds, which the core reads but never invents: the
 * attributes its rows, groups and links carry, and how its keys are named in the palette. One
 * object, and it is given to `useDataTable` rather than to `DataTable`, because the keys are
 * registered where the rows are modelled while the attributes are written where they are drawn,
 * and the two must say the same words. What a row is called is `DataTable`'s own `noun`.
 */
export interface DataTableNames {
  /** The attribute each drawn row carries, holding the row's id: `data-issue-row`. */
  readonly rowAttribute: string;
  /** The attribute a drawn row carries naming the group it sits in. */
  readonly groupAttribute: string;
  /** The attribute on the link inside a row that opening the row follows. */
  readonly linkAttribute: string;
  /** The keys that walk the rows. A table whose rows no reader walks by key - a chart's, which
   *  holds every number its graph draws - names none, and the core binds no key for it. */
  readonly keymap?: RowKeymap;
}

export interface DataTableOptions<Row> {
  readonly rows: Row[];
  readonly columns: ColumnDef<Row>[];
  readonly getRowId: (row: Row) => string;
  /** The caller's `useTableLayout`, made before the columns because a column's width can
   *  follow the box it measures. */
  readonly layout: TableLayoutModel;
  readonly names: DataTableNames;
  readonly state: DataTableState;
  readonly onSortingChange: OnChangeFn<SortingState>;
  readonly onGroupingChange: OnChangeFn<GroupingState>;
  readonly onColumnFiltersChange: OnChangeFn<ColumnFiltersState>;
  readonly onGlobalFilterChange: (search: string) => void;
  readonly onPaginationChange: OnChangeFn<PaginationState>;
  /** Names the view the reader chose. Where it changes, the box goes back to its top and
   *  `ViewportAnchor` does not hold the row in hand: the reader moved, not the rows. */
  readonly viewKey: string;
  /** How tall the caller draws each of its rows, where it draws every row at one height: what
   *  the virtualizer counts a row it has not measured yet at, so the box scrolls the page's whole
   *  height from the first draw and no row moves once it is measured. A table given none counts
   *  an unmeasured row at 64 px until it is drawn. A group's heading is counted at 48 px either
   *  way. */
  readonly rowHeight?: number;
  /** The selected rows, by id. A table without it selects nothing; one with it selects leaf
   *  rows, never a group's heading. */
  readonly selection?: {
    readonly state: RowSelectionState;
    readonly onChange: OnChangeFn<RowSelectionState>;
    /** Told the one row the reader marked by itself, as they mark it: `x` on the row, or the
     *  row's own checkbox, which the caller's column calls it from. A select-all names none. */
    readonly onMark?: (key: string) => void;
  };
  /** What the search box matches: `filterFn` run on `column` alone. Without it the table has
   *  no search. */
  readonly search?: { readonly column: string; readonly filterFn: FilterFn<Row> };
  /** Where the group headings go. Read once, when the table is made, as TanStack reads its row
   *  models once; without it the headings keep TanStack's own order. */
  readonly groupOrder?: GroupOrder<Row>;
  /** Whether the box draws only the rows in its view, as tall as the window leaves it (the
   *  default, `true`), or every row at its own height, the box as tall as they are: a chart's
   *  table, which holds every number its graph draws in the page. */
  readonly virtual?: boolean;
}

/** One line the table draws: a row, or a group's heading. */
export interface DisplayRow<Row> {
  readonly row: TableRow<Row>;
  /** The heading of a group that began on an earlier page, repeated at this page's top. */
  readonly continued?: boolean;
  /** How many of the group's rows this page shows. */
  readonly shown?: number;
}

export interface DataTableModel<Row> {
  readonly table: Table<Row>;
  readonly layout: TableLayoutModel;
  readonly displayRows: readonly DisplayRow<Row>[];
  readonly virtualizer: Virtualizer<HTMLDivElement, Element>;
  /** Whether `virtualizer` draws the rows (`DataTableOptions.virtual`), else every row is drawn. */
  readonly virtual: boolean;
  /** Whether `ViewportAnchor` may hold the row in hand across this commit. */
  readonly anchorEnabled: () => boolean;
  /** Focuses a row or a control inside it, scrolling an undrawn row in first and focusing it once
   *  it lands. A `"nearest"` hand-off places the control whole, measured once drawn, rather than
   *  letting the row's approximate virtual offset decide where it ends up. */
  readonly focusRow: FocusRow;
  readonly names: DataTableNames;
}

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

/**
 * The one TanStack table of the web app, for rows of any type: its sorting, filtering,
 * grouping, paging and selection, the lines a page draws, the virtual rows that draw them and
 * the keys that walk them. The caller keeps the view and the layout, draws each row and gives
 * the words everything here is named by (`names`); the core keeps which groups are open.
 */
export function useDataTable<Row>({
  columns,
  getRowId,
  groupOrder,
  layout,
  names,
  onColumnFiltersChange,
  onGlobalFilterChange,
  onGroupingChange,
  onPaginationChange,
  onSortingChange,
  rowHeight = 64,
  rows,
  search,
  selection,
  state,
  viewKey,
  virtual = true,
}: DataTableOptions<Row>): DataTableModel<Row> {
  const [expanded, setExpanded] = useState<ExpandedState>(true);
  const [sortedRowModel] = useState(() =>
    groupOrder === undefined ? getSortedRowModel<Row>() : sortedByGroup(groupOrder)
  );
  const table = useReactTable({
    data: rows,
    columns,
    state: {
      ...state,
      columnVisibility: layout.visibility,
      expanded,
      rowSelection: selection?.state ?? NO_SELECTION,
      // `columnSizing` is handed over below, once the headers' widths are folded into it.
      columnOrder: layout.order,
      columnPinning: { left: layout.responsive.pinned },
    },
    getRowId,
    onColumnSizingChange: layout.setSizing,
    onColumnOrderChange: layout.setOrder,
    columnResizeMode: "onChange",
    onSortingChange,
    onGroupingChange,
    onColumnFiltersChange,
    onColumnVisibilityChange: layout.setVisibility,
    onPaginationChange,
    // TanStack types this handler `OnChangeFn<any>` and may hand it an updater function, so the
    // caller's string setter gets the resolved search, never an updater it cannot read.
    onGlobalFilterChange: (updater) =>
      onGlobalFilterChange(functionalUpdate<string>(updater, state.globalFilter)),
    onExpandedChange: setExpanded,
    onRowSelectionChange: selection?.onChange,
    globalFilterFn: search?.filterFn,
    getColumnCanGlobalFilter: (column) => column.id === search?.column,
    enableRowSelection: selection === undefined ? false : (row) => !row.getIsGrouped(),
    autoResetPageIndex: false,
    // A page holds leaf rows, so a big group spans pages instead of making one page huge.
    paginateExpandedRows: true,
    autoResetExpanded: false,
    groupedColumnMode: false,
    getCoreRowModel: getCoreRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    getSortedRowModel: sortedRowModel,
    getGroupedRowModel: getGroupedRowModel(),
    getExpandedRowModel: getExpandedRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
  });
  // No column is drawn narrower than its header. The layout folds each header's width into the
  // width it gives a column before it pins (`TableLayoutModel.measureHeader`), so the pins hold
  // their share; a column it gives no width takes the larger of its definition's width and its
  // header's here, and TanStack still keeps each at its definition's `minSize`. Folded in once
  // TanStack has resolved each column's id and own width, then handed to it as the sizing every
  // width, offset and total is read from.
  const leafColumns = table.getAllLeafColumns();
  const laidOut = layout.responsive.sizing;
  const { headerWidths } = layout;
  const columnSizing = useMemo(() => {
    const sizing: ColumnSizingState = { ...laidOut };
    for (const column of leafColumns) {
      const header = headerWidths[column.id];
      if (header !== undefined)
        sizing[column.id] = Math.max(
          laidOut[column.id] ?? column.columnDef.size ?? defaultColumnSizing.size,
          header
        );
    }
    return sizing;
  }, [headerWidths, laidOut, leafColumns]);
  table.setOptions((options) => ({ ...options, state: { ...options.state, columnSizing } }));

  const pageRows = table.getRowModel().rows;
  // A page is a flat slice of leaves, so its last heading can be one whose rows all start on
  // the next page. A heading with nothing under it here is left for the page that holds its
  // rows; the ones that stay say how many of their rows this page shows. A collapsed group
  // keeps its heading whatever the page holds — it is the only way back to its rows. TanStack
  // keeps the page's rows one array while nothing that orders, filters, groups or opens them
  // changes, so the lines are one array too, and a box that draws every row draws none of them
  // again for a render of anything else (`EveryLine`).
  const { displayRows, leafIds } = useMemo(() => {
    const continued =
      pageRows[0] !== undefined && !pageRows[0].getIsGrouped()
        ? pageRows[0].getParentRow()
        : undefined;
    const onThisPage = new Map<string, number>();
    const leaves: string[] = [];
    for (const row of pageRows)
      if (!row.getIsGrouped()) {
        leaves.push(row.id);
        const group = row.getParentRow()?.id;
        if (group !== undefined) onThisPage.set(group, (onThisPage.get(group) ?? 0) + 1);
      }
    const lines: DisplayRow<Row>[] = [
      ...(continued === undefined
        ? []
        : [{ row: continued, continued: true, shown: onThisPage.get(continued.id) }]),
      ...pageRows.flatMap((row) => {
        if (!row.getIsGrouped()) return [{ row }];
        if (!row.getIsExpanded()) return [{ row }];
        const here = onThisPage.get(row.id) ?? 0;
        return here === 0 ? [] : [{ row, shown: here }];
      }),
    ];
    return { displayRows: lines, leafIds: leaves };
  }, [pageRows]);
  // The box measures itself: `useTableLayout` observes its size and the section around it, so
  // neither the rows this page holds nor a notice above the table is measured from here. What it
  // is told is which rows the page holds - its leaves, gathered in the walk above - whose cells
  // count toward the widths of the columns that fit what they hold (`LayoutColumns.fits`)
  // whether the box has drawn them or not.
  const pageRowIds = leafIds.join("\n");
  const { setPageRows } = layout;
  useLayoutEffect(() => {
    setPageRows(pageRowIds === "" ? [] : pageRowIds.split("\n"));
  }, [pageRowIds, setPageRows]);
  // A box that draws every row builds no virtual one: its virtualizer watches no size or scroll.
  const virtualizer = useVirtualizer({
    count: virtual ? displayRows.length : 0,
    enabled: virtual,
    getScrollElement: () => layout.scrollRef.current,
    estimateSize: (index) => (displayRows[index]?.row.getIsGrouped() ? 48 : rowHeight),
    getItemKey: (index) => {
      const entry = displayRows[index];
      return entry === undefined ? index : lineKey(entry);
    },
    initialRect: { width: 1000, height: 600 },
    overscan: 12,
  });

  const focusRow = useRowKeymap({
    displayRows,
    keymap: names.keymap,
    landNearest: (element, from) => {
      const box = layout.scrollRef.current;
      if (box === null) return;
      // The index scroll only draws the row. Once it is drawn, it must not retarget the box
      // after the checkbox's measured position has taken over.
      if (from !== undefined) virtualizer.cancelScroll();
      landNearest(
        element,
        box.querySelector("thead th"),
        from === undefined ? undefined : { box, top: from }
      );
    },
    linkAttribute: names.linkAttribute,
    onMark: selection?.onMark,
    rowAttribute: names.rowAttribute,
    rowsById: table.getCoreRowModel().rowsById,
    scrollRef: layout.scrollRef,
    scrollToIndex: (index) => virtualizer.scrollToIndex(index, { align: "auto" }),
  });
  const previousView = useRef(viewKey);
  useLayoutEffect(() => {
    const rows = layout.scrollRef.current;
    if (previousView.current !== viewKey && rows !== null) putTheBoxAt(rows, 0);
    previousView.current = viewKey;
  }, [viewKey, layout.scrollRef]);

  return {
    anchorEnabled: () => previousView.current === viewKey,
    displayRows,
    focusRow,
    layout,
    names,
    table,
    virtual,
    virtualizer,
  };
}

/** What a drawn line is handed: where it sits, and the ref that measures its height. */
export interface LineProps {
  readonly index: number;
  readonly measure: (element: Element | null) => void;
}

/** What a cell draws: its column's `cell` renderer, handed the cell's context, as TanStack draws
 *  it. A caller's `renderRow` puts it in the cell it draws under the cell's header. */
export function cellContent<Row>(cell: Cell<Row, unknown>): ReactNode {
  return flexRender(cell.column.columnDef.cell, cell.getContext());
}

/** Whether a cell of `column` draws the divider at the pinned columns' right edge: it is the
 *  last pinned column, and something the box scrolls under it follows it - another column, or
 *  the cell each row draws after its columns (`trailing`). Pinned columns that nothing follows
 *  end where the table does, which on a phone's box is the box's own right border (the
 *  priorities table's place and title), and a divider there would draw that line twice. The
 *  header row and each row's cells ask it alike, so the line runs the table's height or not at
 *  all. */
export function drawsPinnedDivider<Row>(column: Column<Row, unknown>, trailing: boolean): boolean {
  return (
    column.getIsPinned() === "left" &&
    column.getIsLastColumn("left") &&
    (trailing || !column.getIsLastColumn())
  );
}

/**
 * What draws the filter in a column's header cell. The caller's, never the cell's own choice:
 * one page's filter reads a registry of facets with a count against each value, another reads
 * the column's own values, and a third narrows by two ends of a range. A caller that gives none
 * gets the shared `ColumnFilter`, counting with `filterCounts` in the table's `noun`, at the
 * table's `size`.
 */
export type ColumnFilterRenderer<Row> = (props: {
  readonly column: Column<Row, unknown>;
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
}) => ReactNode;

/** One word a table counts in, singular and plural. Both are spelled out because no rule turns
 *  one into the other: "priority" is "priorities", never "prioritys". */
export interface Noun {
  readonly one: string;
  readonly many: string;
}

/** What one row of a table is called, which its header filters and its pager count in, with
 *  the two other words the pager counts in. Every caller says its own, because only the caller
 *  knows what its rows are: the project List counts issues, in groups, over rows, and the
 *  priorities table priorities. */
export interface RowNoun extends Noun {
  /** What a grouping of the rows makes: `in 4 groups`. */
  readonly group: Noun;
  /** What the lines a page holds are called: `Rows 1–25 of 40`, `All 40 rows`, `Rows per
   *  page`. */
  readonly line: Noun;
}

/**
 * A table drawn plain, as the eval platform draws a chart's own table (a `grid`'s, a facet's, a
 * `text`'s): the browser lays its columns out by what they hold, at no width the layout gives and
 * the reader drags; each header is its column's name alone, its words wrapping as the browser
 * wraps them, with no sort, filter, resize edge or drag; and the box around draws no border of its
 * own. A column group's header spans its columns over a row of their own headers.
 */
export interface PlainLayout {
  /** Whether the table is as wide as its box at the least, or as wide as what it holds. */
  readonly fill: boolean;
  /** The width some columns' headers are drawn at, by column id, as a CSS width: a share of the
   *  table, `"20%"`. A column it does not name takes the width the browser gives it. */
  readonly widths?: Readonly<Partial<Record<string, string>>>;
}

export interface DataTableProps<Row> {
  readonly model: DataTableModel<Row>;
  /** The table's accessible name: none only for a table that stands in a figure the figure's
   *  title names, where the eval platform's own table draws none (a plain table's). */
  readonly label: string | undefined;
  /** The `data-testid` of the box the rows scroll in. */
  readonly scrollTestId: string;
  /** What the box says when no row is listed. */
  readonly empty: ReactNode;
  /** The column whose header filter is open, which the caller keeps: what it reads can depend
   *  on it. */
  readonly openFilter: string | undefined;
  readonly onOpenFilterChange: (id: string | undefined) => void;
  /** How many rows each value of the open filter's column would list. */
  readonly filterCounts: ReadonlyMap<string, number>;
  /** Which values of the open filter's column `filterCounts` has counted for the rows the
   *  reader's narrowing lists: every value (`true`, and a table given none), no value (`false`),
   *  or each value the caller's function answers true for, given the column's id and the value.
   *  A value is not counted while `filterCounts` is the previous answer's, kept on screen while
   *  the read for a new narrowing is out, or while a read that the value's count counts has not
   *  answered. The shared filter draws no count beside a value that is not counted, and its
   *  count beside every other (`ColumnFilter`'s `counted`). */
  readonly filterCounted?: boolean | ((column: string, value: string) => boolean);
  /** By column id, the filter values whose rows are not loaded yet, which say `load` rather
   *  than a count. Kept apart from the column definitions: a new definition is a new component
   *  to React, so a change there would draw every cell anew. */
  readonly filterUnloaded?: ReadonlyMap<string, readonly string[]>;
  /** Draws one row: a `<tr>` carrying the caller's own row attribute, the row's id, which the
   *  keys, the box's height and the columns that fit what they hold read (`LayoutColumns.fits`),
   *  with one cell under each header in the headers' order, `data-index`, which the table writes
   *  the row's `aria-rowindex` from, and `ref={measure}`. A `<tr>` is a row to the page's focus
   *  hand-offs by its element alone (`row-marker.ts`'s `ROW_SELECTOR`). */
  readonly renderRow: (props: LineProps & { readonly row: TableRow<Row> }) => ReactNode;
  /** Draws one group's heading, with `data-index` and `ref={measure}`, as `renderRow` does. */
  readonly renderGroup: (props: LineProps & { readonly entry: DisplayRow<Row> }) => ReactNode;
  /** What one row of this table is, which the shared header filter and the pager count in. */
  readonly noun: RowNoun;
  /** The pager drawn under the box, in the caller's own words. A table given none draws none:
   *  a listing that fits one page, or one paged elsewhere, has no line to show. */
  readonly pager?: PagerOptions;
  /** How much room the controls the table draws take (`ControlSize`): the pager's steps and its
   *  list of page sizes, and each header's shared filter. The page passes the size the rest of
   *  its controls take. The header cells, the rows and their cells are drawn the same at every
   *  size. */
  readonly size?: ControlSize;
  /** Draws the filter in a header cell, for every column that filters. */
  readonly renderFilter?: ColumnFilterRenderer<Row>;
  /** The column that takes what a box wider than the columns has to spare, and is never drawn
   *  narrower than its own width: the rows then reach the box's right edge rather than stop
   *  short of it. The Delivery list names its `title`, which took the rest of its rows before
   *  they were drawn here. A caller that names none, or names a column that is hidden or
   *  pinned, draws every column at its own width. */
  readonly fillColumn?: string;
  /** The column whose header stacks its sort and its filter one above the other in a phone's box
   *  (`useTableLayout`'s `compact`), where the two side by side leave the name of a narrow column
   *  unreadable. The List and the Delivery list each name their `title`; a caller that names none
   *  stacks none, and every header keeps the two side by side at every width. */
  readonly stackColumn?: string;
  /** The column whose header offers its sort and no filter in a phone's box: the priorities
   *  table's `#`, which a phone draws beside the one cell that holds the rest of the row, too
   *  narrow for a filter's 44 px target beside its sort's without covering the next header's. A
   *  desktop's box draws its filter. */
  readonly sortOnlyOnPhone?: string;
  /** Whether the box ends with its last row rather than standing empty down to the window's
   *  foot: it takes its own rows' height, with the height the window leaves it as its most
   *  (`useTableLayout`'s `boxHeight`), so the rows scroll inside it only once they are more
   *  than the window holds. Unset, the box is always that height. */
  readonly fitRows?: boolean;
  /** The width of a last, unheaded column that each row draws itself (`DataTableCells`'
   *  `trailing`). */
  readonly trailingWidth?: number;
  /** Whether a press of the reader's is taking row `id` out of the view (`ViewportAnchor`'s
   *  `leaving`). The rows after such a row move up into its place, and the box does not scroll to
   *  hold the row in hand where it stood. A row no press names, taken away by a live update, is
   *  made up for, so the rows in view stay where they were. A table given none names no row. */
  readonly leaving?: (id: string) => boolean;
  /** Draws the table plain (`PlainLayout`) rather than at the layout's widths, under the headers
   *  that sort, filter, resize and reorder its columns. Unset, the layout's. */
  readonly plain?: PlainLayout;
  /** The `data-*` marks the `<table>` carries beside its name, which its readers find it by: a
   *  facet chart's `data-facet`. */
  readonly marks?: Readonly<Record<`data-${string}`, string | boolean>>;
}

/** One header cell: its sort control, which doubles as the handle that drags the column
 *  elsewhere, its filter, and the edge that resizes it; a column group's spans its columns. It
 *  measures the width it draws its header at with nothing cut once per layout and whenever a sort
 *  of its column starts or ends, which its column is never drawn narrower than. A plain table's
 *  (`PlainLayout`) is its column's name alone, which nothing measures. */
function TableHeaderCell<TData>({
  boxWidth,
  compact,
  divider,
  dragColumn,
  header,
  measure,
  openFilter,
  order,
  plain,
  renderFilter,
  setDragColumn,
  setOpenFilter,
  setOrder,
  sortOnly,
  stacked,
  width,
}: {
  /** The box's width as the layout last measured it: a new one is a new layout, in which this
   *  header is measured again. */
  boxWidth: number;
  /** A phone's box (`useTableLayout`'s `compact`), where every header stands on one line at its
   *  column's left edge but the stacked one. */
  compact: boolean;
  /** Whether it draws the pinned columns' divider at its right (`drawsPinnedDivider`). */
  divider: boolean;
  dragColumn: string | undefined;
  header: Header<TData, unknown>;
  /** Takes the width this header draws at with nothing cut (`TableLayoutModel.measureHeader`). */
  measure: (columnId: string, width: number) => void;
  openFilter: string | undefined;
  /** The columns in the order they are shown, which a drop rewrites. */
  order: readonly string[];
  /** Whether the table is drawn plain (`DataTableProps.plain`). */
  plain: boolean;
  /** Draws this column's filter, which the cell never chooses for itself. */
  renderFilter: ColumnFilterRenderer<TData>;
  setDragColumn: (id: string | undefined) => void;
  setOpenFilter: (id: string | undefined) => void;
  setOrder: (next: string[]) => void;
  /** Whether this header offers its sort and no filter (`DataTableProps.sortOnlyOnPhone`). */
  sortOnly: boolean;
  /** Whether this header stacks its sort and its filter one above the other: the caller's
   *  `stackColumn`, in a phone's box. */
  stacked: boolean;
  /** The width it is drawn at: its column's, in pixels; none for the column that takes what the
   *  table has over the others' widths (the caller's `fillColumn`), which a fixed table gives the
   *  rest; or a plain table's CSS width for it, if any (`PlainLayout.widths`). */
  width: number | string | undefined;
}): ReactNode {
  const column = header.column;
  const pinned = column.getIsPinned() === "left";
  // On a desktop a column of counts is as narrow as its numbers: its words stand at its right
  // edge, over the numbers, after the sort arrow. Its words, and those of a header that wraps
  // (`wrap`), take a second line rather than be cut, and such a header draws no sort arrow's
  // place while it is not sorted: in a column that narrow its gap is width the longest word
  // needs. A phone's box draws each of them on one line at its column's left edge, as it draws
  // every other header: the column scrolls inside the box, as wide as its header needs there. A
  // plain table's words wrap wherever the browser lays them out narrower than they are.
  const { numeric = false, wrap = numeric || plain } =
    (compact ? undefined : column.columnDef.meta) ?? {};
  const sorted = column.getIsSorted();
  // A header draws its sort mark in a slot `SORT_MARK_WIDTH` wide while the table is sorted by its
  // column, and an empty place no wider than nothing while it is not; a header that wraps (`wrap`)
  // draws no place at all then. So an unsorted column is as wide as its label and filter need, and
  // a sort widens it by the slot rather than move or cut the label (`headerWidth`).
  const isSorted = sorted !== false;
  const mark =
    wrap && !isSorted ? null : (
      <span
        className={`shrink-0 ${textMutedOnCanvas}`}
        style={isSorted ? { width: SORT_MARK_WIDTH } : undefined}
      >
        {sorted === false ? "" : { asc: "▲", desc: "▼" }[sorted]}
      </span>
    );
  const sortable = !plain && column.getCanSort();
  const filterable = !plain && column.getCanFilter() && !sortOnly;
  const label = column.columnDef.header;
  const cellRef = useRef<HTMLTableCellElement>(null);
  const partsRef = useRef<HTMLSpanElement>(null);
  const sortRef = useRef<HTMLButtonElement>(null);
  const labelRef = useRef<HTMLSpanElement>(null);
  const filterRef = useRef<HTMLSpanElement>(null);
  // What the header draws whole changes with the layout (its breakpoint's padding, gaps and
  // filter button), its label, whether it sorts, filters and wraps, and whether the table is
  // sorted by its column now, which draws the mark's slot; not with its column's width, which the
  // measure does not read. A header that wraps takes more lines rather than be cut, so its words
  // on one line are no minimum of its column: the layout reads what it needs
  // (`LayoutColumns.wrappedHeaders`).
  // biome-ignore lint/correctness/useExhaustiveDependencies: `boxWidth`, `filterable`, `label` and `sortable` are the triggers, not reads
  useLayoutEffect(() => {
    const cell = cellRef.current;
    const parts = partsRef.current;
    const text = labelRef.current;
    if (plain || cell === null || parts === null || text === null) return;
    if (wrap) {
      measure(column.id, 0);
      return;
    }
    const filter = filterRef.current;
    const sort = sortRef.current;
    measure(
      column.id,
      headerWidth({ cell, filter, label: text, parts, sort, sorted: isSorted, stacked })
    );
  }, [boxWidth, column.id, filterable, isSorted, label, measure, plain, sortable, stacked, wrap]);
  return (
    <th
      aria-sort={sorted === "asc" ? "ascending" : sorted === "desc" ? "descending" : undefined}
      className={`sticky top-0 border-b px-1 py-2 pr-2 text-left align-middle text-xs font-semibold md:px-2 ${borderDefault} ${surfaceBg} ${textSecondaryOnCanvas} ${pinned ? "z-30" : "z-20"} ${divider ? "border-r" : ""}`}
      colSpan={header.colSpan > 1 ? header.colSpan : undefined}
      data-column={column.id}
      onDragOver={(event) => {
        if (dragColumn !== undefined && !pinned) event.preventDefault();
      }}
      onDrop={() => {
        if (dragColumn === undefined || pinned || dragColumn === column.id) return;
        setOrder(reorder(order, dragColumn, column.id));
        setDragColumn(undefined);
      }}
      ref={cellRef}
      scope={header.subHeaders.length > 0 ? "colgroup" : undefined}
      style={{ width, left: pinned ? column.getStart("left") : undefined }}
    >
      <span
        className={`flex ${numeric ? "justify-end" : "justify-between"} ${stacked ? "flex-col items-center" : "items-center gap-0 md:gap-1"}`}
        ref={partsRef}
      >
        {sortable ? (
          <button
            className={`flex min-w-0 items-center gap-1 ${numeric ? "text-right" : wrap ? "text-left" : "whitespace-nowrap"}`}
            draggable={!pinned}
            onClick={column.getToggleSortingHandler()}
            onDragEnd={() => setDragColumn(undefined)}
            onDragStart={() => setDragColumn(column.id)}
            ref={sortRef}
            // The hint opens with "Sort", as main's does, and names the column, which the name's
            // ellipsis may have cut.
            title={`Sort${typeof label === "string" ? ` by ${label}` : ""} (shift-click to add a second sort)${pinned ? "" : "; drag to move the column"}`}
            type="button"
          >
            {numeric ? mark : null}
            {numeric || wrap ? (
              <span ref={labelRef}>{flexRender(label, header.getContext())}</span>
            ) : (
              <TruncatedText className="min-w-0">
                <span ref={labelRef}>{flexRender(label, header.getContext())}</span>
              </TruncatedText>
            )}
            {numeric ? null : mark}
          </button>
        ) : (
          // `contents`, so what the header draws - its words, or a control such as the select
          // column's checkbox - is the row's own flex item, centred in it, while the measure still
          // reads it through this span (`headerWidth`).
          <span className={wrap ? "contents" : "contents whitespace-nowrap"} ref={labelRef}>
            {flexRender(label, header.getContext())}
          </span>
        )}
        {filterable ? (
          <span className="flex shrink-0" ref={filterRef}>
            {renderFilter({
              column,
              onOpenChange: (open) => setOpenFilter(open ? column.id : undefined),
              open: openFilter === column.id,
            })}
          </span>
        ) : null}
      </span>
      {!plain && column.getCanResize() ? (
        <span
          aria-hidden
          className={`absolute top-0 right-0 h-full w-1.5 cursor-col-resize touch-none select-none ${column.getIsResizing() ? tableResizeActive : tableResizeHover}`}
          onDoubleClick={() => column.resetSize()}
          onMouseDown={header.getResizeHandler()}
          onTouchStart={header.getResizeHandler()}
        />
      ) : null}
    </th>
  );
}

/** The control a group's heading line that left the table under the reader's press hands the
 *  focus to (`DataTable`), `index` being the lost control's place among that line's controls
 *  (`useFocusPlace`'s `fallback`). Among the heading lines `body` draws now, the one at the lost
 *  line's place - the first whose `data-index` is at or after the lost line's, which stays on its
 *  detached element - else the nearest before it, then each one before that: the control at that
 *  place in its own line (the next heading's Epic actions for a lost Epic actions), else the
 *  nearest before that place there. Only a control the reader can see now (`inSightNow`) is named;
 *  where none is, this names none, and the table's own stop takes the focus (`DataTable`). After
 *  an epic merge moves the source's issues under the target's heading line, the read that
 *  removes the source's line moves the target's line into its place. */
function headingAtPlace(
  body: HTMLTableSectionElement | null,
  lost: Element,
  index: number
): HTMLElement | null {
  if (body === null || !body.isConnected) return null;
  const place = Number(lost.getAttribute("data-index"));
  const lines = [...body.children].filter((line) =>
    line.hasAttribute(HAND_OFF_CONTAINER_ATTRIBUTE)
  );
  const after = lines.findIndex((line) => Number(line.getAttribute("data-index")) >= place);
  const at = after === -1 ? lines.length : after;
  // The line at the place, then each line before it, nearest first. One read of each box's style
  // for them all (`inSightNow`).
  const clips = new Map<Element, boolean>();
  for (const line of lines.slice(0, at + 1).reverse()) {
    const controls = focusableIn(line);
    for (let spot = Math.min(index, controls.length - 1); spot >= 0; spot -= 1) {
      const control = controls[spot];
      if (control !== undefined && inSightNow(control, clips)) return control;
    }
  }
  return null;
}

/**
 * The width a header cell draws its header at with nothing cut, whatever width its column has
 * now: the cell's padding and border; its label; where the column sorts, the sort button's gap
 * and, while the table is sorted by the column, the sort mark's slot beside the label
 * (`SORT_MARK_WIDTH`); and its filter button, beside the label across the row's gap or, in a
 * header that stacks them, under it. The label and the filter button are read by a range over
 * what each holds, since the sort button clips its label once the column is narrower while the
 * label's text keeps its width.
 */
function headerWidth({
  cell,
  filter,
  label,
  parts,
  sort,
  sorted,
  stacked,
}: {
  cell: HTMLElement;
  /** The filter button's box, where the column filters. */
  filter: HTMLElement | null;
  label: HTMLElement;
  /** The row that holds the sort button, or the label, and the filter. */
  parts: HTMLElement;
  /** The sort button, where the column sorts: the label and the mark's place. */
  sort: HTMLElement | null;
  /** Whether the table is sorted by the column now, so its header draws the mark's slot. */
  sorted: boolean;
  stacked: boolean;
}): number {
  const px = (value: string) => Number.parseFloat(value) || 0;
  const drawn = (node: Node) => {
    const range = document.createRange();
    range.selectNodeContents(node);
    return range.getBoundingClientRect().width;
  };
  const named =
    drawn(label) +
    (sort === null ? 0 : px(getComputedStyle(sort).columnGap) + (sorted ? SORT_MARK_WIDTH : 0));
  const content =
    filter === null
      ? named
      : stacked
        ? Math.max(named, drawn(filter))
        : named + px(getComputedStyle(parts).columnGap) + drawn(filter);
  return Math.ceil(cellEdges(getComputedStyle(cell)) + content);
}

/** A line drawn outside the virtualizer, whose height nothing measures. */
const NO_MEASURE = (): void => undefined;

/** What draws every line of a box that draws all its rows (`EveryLine`). */
interface EveryLineProps<Row> {
  readonly displayRows: readonly DisplayRow<Row>[];
  /** The table's column definitions: a row object stays the same when the caller gives new
   *  ones, while each cell draws through its column's own (a cell that reads the caller's state,
   *  a run picked, does so through it). */
  readonly columns: readonly ColumnDef<Row>[];
  /** The columns shown, in order, by id: a row object stays the same when they change, its
   *  cells do not. */
  readonly shown: string;
  readonly renderGroup: DataTableProps<Row>["renderGroup"];
  readonly renderRow: DataTableProps<Row>["renderRow"];
}

/** The key of a line of the box: its row's id, a group's continued heading apart from its own. */
function lineKey<Row>(entry: DisplayRow<Row>): string {
  return `${entry.continued ? "continued-" : ""}${entry.row.id}`;
}

/** One line of the box: a group's heading or a row, as the caller draws each. */
function drawLine<Row>(
  entry: DisplayRow<Row>,
  line: LineProps,
  renderGroup: DataTableProps<Row>["renderGroup"],
  renderRow: DataTableProps<Row>["renderRow"]
): ReactNode {
  return entry.row.getIsGrouped()
    ? renderGroup({ ...line, entry })
    : renderRow({ ...line, row: entry.row });
}

/** Every line of a box that draws all its rows, drawn again only when the lines, the columns'
 *  definitions, the columns shown or how a line is drawn change: a render of the table for
 *  anything else, its box or a header measured, draws none of its rows again. */
function EveryLineOf<Row>({ displayRows, renderGroup, renderRow }: EveryLineProps<Row>): ReactNode {
  return displayRows.map((entry, index) => (
    <Fragment key={lineKey(entry)}>
      {drawLine(entry, { index, measure: NO_MEASURE }, renderGroup, renderRow)}
    </Fragment>
  ));
}

const EveryLine = memo(EveryLineOf) as typeof EveryLineOf;

/**
 * The table `useDataTable` describes: its scroll box, with the headers that sort, filter,
 * resize and reorder the columns, the rows the caller draws (the virtual ones, or every one), and,
 * where the caller asks for one, the pager under it; or, drawn plain (`PlainLayout`), with the
 * columns as wide as what they hold under headers that only name them.
 *
 * A focused control a commit takes out of a drawn row that stays - the List's Start next once
 * its issue starts next - hands the focus to the control now at its place in that row, else to
 * the one before it, passing over every control that takes typed text, else to the row itself,
 * which takes the focus as the row keys' `focusRow` gives it, each only while the reader can see
 * it, else to the main content's own stop with no scroll (`useFocusPlace`). A group's heading line
 * is a row to this hand-off too (`HAND_OFF_CONTAINER`), though the row keys never stop on it and it
 * takes no focus itself. A row that leaves altogether under the reader's own press walks the focus
 * back from where it stood in the main content (`walkBackInRegion`). A heading line that leaves so,
 * as an epic's heading does once a merge has moved its last issue out, hands the focus to the
 * heading line now at its place among the table's heading lines, at the lost control's place in
 * that line, else to the heading line before it, each only while the reader can see it, else to the
 * table's own stop with no scroll (`headingAtPlace`): a heading line is a row of the table's own
 * kind, so the one at its place is at its place, as a row at a row's place is.
 * A focused row the box scrolls out of its drawn window is no case of a hand-off: it goes with
 * the focus, which is left on the page rather than pulling the box back to where the row was.
 *
 * The table says how many rows it has (`aria-rowcount`) and each drawn line where it sits among
 * them (`aria-rowindex`), so a screen reader hears the whole page's rows rather than the drawn
 * ones alone.
 */
export function DataTable<Row>({
  empty,
  fillColumn,
  filterCounted,
  filterCounts,
  filterUnloaded,
  fitRows = false,
  label,
  leaving,
  marks,
  model,
  noun,
  onOpenFilterChange,
  openFilter,
  pager,
  plain,
  renderFilter,
  renderGroup,
  renderRow,
  scrollTestId,
  size = "comfortable",
  sortOnlyOnPhone,
  stackColumn,
  trailingWidth = 0,
}: DataTableProps<Row>): ReactNode {
  const { displayRows, layout, names, table, virtualizer } = model;
  const body = useRef<HTMLTableSectionElement>(null);
  // A focus is counted in the row around it, or in the group's heading line around it, which the
  // caller's row attribute never names (`HAND_OFF_CONTAINER`). A heading line that has left the
  // table names the heading line now at its place, and the table's own stop past it.
  const noteFocus = useFocusPlace(
    (element) => element.closest(`[${names.rowAttribute}], [${HAND_OFF_CONTAINER_ATTRIBUTE}]`),
    (row, index) => {
      if (row.isConnected) return row instanceof HTMLElement ? row : null;
      return row.hasAttribute(HAND_OFF_CONTAINER_ATTRIBUTE)
        ? headingAtPlace(body.current, row, index)
        : null;
    },
    (row) =>
      !row.isConnected && row.hasAttribute(HAND_OFF_CONTAINER_ATTRIBUTE)
        ? (body.current?.closest("table") ?? null)
        : null
  );
  const [dragColumn, setDragColumn] = useState<string>();
  // The order a drop rewrites, read once rather than per header cell.
  const columnOrder = table.getAllLeafColumns().map((column) => column.id);
  // The caller's `fillColumn`, where it is drawn and scrolls with the rest. A pinned column
  // keeps its own width, because the pinned columns after it are held at the sum of theirs.
  const filled = table
    .getVisibleLeafColumns()
    .some((column) => column.id === fillColumn && !column.getIsPinned());
  const virtualRows = virtualizer.getVirtualItems();
  // The space the rows above and below the drawn window would take.
  const first = virtualRows[0];
  const last = virtualRows.at(-1);
  // The rows `aria-rowcount` and `aria-rowindex` count, every line of the page whether drawn
  // or not: the header's, one per TanStack header group (`getHeaderGroups`), then `displayRows`,
  // the page's lines - TanStack's row model for this page (`getRowModel`, after grouping,
  // expanding and paging, an open group's heading among its rows), with the heading of a group
  // the page before began repeated at its top and a heading whose rows all fall on the next page
  // left off.
  const headerGroups = table.getHeaderGroups();
  // Each drawn line's place among those rows, 1-based with the header's first. The caller draws
  // every line's `<tr>`, so the place is written onto it here after each commit, from the
  // `data-index` every line carries: its index in `displayRows`.
  useLayoutEffect(() => {
    for (const line of body.current?.children ?? []) {
      const index = line.getAttribute("data-index");
      if (index === null) continue;
      const place = String(headerGroups.length + Number(index) + 1);
      if (line.getAttribute("aria-rowindex") !== place) line.setAttribute("aria-rowindex", place);
    }
  });
  // The shared filter, for a caller that asked for no other: it counts with what the table was
  // handed, in what the caller calls its rows.
  const drawFilter: ColumnFilterRenderer<Row> =
    renderFilter ??
    (({ column, onOpenChange, open }) => (
      <ColumnFilter
        column={column}
        counted={
          typeof filterCounted === "function"
            ? (value) => filterCounted(column.id, value)
            : filterCounted
        }
        counts={column.id === openFilter ? filterCounts : EMPTY_COUNTS}
        noun={noun}
        onOpenChange={onOpenChange}
        open={open}
        size={size}
        unloaded={filterUnloaded?.get(column.id) ?? NONE_UNLOADED}
      />
    ));

  return (
    <>
      <div
        className={
          plain === undefined
            ? `min-w-0 overflow-auto rounded-xl border ${borderDefault}`
            : "min-w-0 overflow-auto"
        }
        ref={layout.attachBox}
        data-control={CONTROL.dataTable}
        data-testid={scrollTestId}
        style={{
          overflowAnchor: "none",
          // A box that draws every row is as tall as they are; one that draws the rows in its
          // view is the height the window leaves it, or, fitting its rows, that height at most.
          height: model.virtual && !fitRows ? layout.boxHeight : undefined,
          maxHeight: model.virtual && fitRows ? layout.boxHeight : undefined,
          scrollPaddingTop: 64,
        }}
      >
        <ViewportAnchor
          item={names.rowAttribute}
          className={plain === undefined ? "w-max min-w-full" : undefined}
          group={names.groupAttribute}
          leaving={leaving}
          scroller={layout.scrollRef}
          enabled={model.anchorEnabled}
        >
          <table
            {...marks}
            aria-label={label}
            aria-rowcount={headerGroups.length + displayRows.length}
            className={
              plain === undefined
                ? "table-fixed border-separate border-spacing-0 text-sm"
                : plain.fill
                  ? "w-full border-collapse text-sm"
                  : "border-collapse text-sm"
            }
            // A table with a column to fill is at least as wide as the box, and the column takes
            // what that is over the others' widths (`TableHeaderCell`'s `width`). A plain table is
            // as wide as the browser lays what it holds out.
            style={
              plain === undefined
                ? {
                    minWidth: filled ? "100%" : undefined,
                    width: table.getTotalSize() + trailingWidth,
                  }
                : undefined
            }
          >
            <thead>
              {headerGroups.map((group, index) => (
                <tr aria-rowindex={index + 1} key={group.id}>
                  {group.headers.map((header) =>
                    // Over a column outside the group a header of this row spans: its own header
                    // stands in the row under.
                    header.isPlaceholder ? (
                      <th className={`sticky top-0 z-20 ${surfaceBg}`} key={header.id} />
                    ) : (
                      <TableHeaderCell
                        boxWidth={layout.boxWidth}
                        compact={layout.responsive.compact}
                        divider={drawsPinnedDivider(header.column, trailingWidth > 0)}
                        dragColumn={dragColumn}
                        header={header}
                        key={header.id}
                        measure={layout.measureHeader}
                        openFilter={openFilter}
                        order={columnOrder}
                        plain={plain !== undefined}
                        renderFilter={drawFilter}
                        setDragColumn={setDragColumn}
                        setOpenFilter={onOpenFilterChange}
                        setOrder={layout.setOrder}
                        sortOnly={layout.responsive.compact && header.column.id === sortOnlyOnPhone}
                        stacked={layout.responsive.compact && header.column.id === stackColumn}
                        width={
                          plain !== undefined
                            ? plain.widths?.[header.column.id]
                            : filled && header.column.id === fillColumn
                              ? undefined
                              : header.getSize()
                        }
                      />
                    )
                  )}
                  {trailingWidth === 0 ? null : (
                    <th
                      className={`sticky top-0 z-20 border-b ${borderDefault} ${surfaceBg}`}
                      style={{ width: trailingWidth }}
                    />
                  )}
                </tr>
              ))}
            </thead>
            <tbody {...ARM_ON_PRESS} onFocus={noteFocus} ref={body}>
              {first ? <tr aria-hidden style={{ height: first.start }} /> : null}
              {model.virtual ? (
                virtualRows.map(({ index, key }) => {
                  const entry = displayRows[index];
                  if (entry === undefined) return null;
                  return (
                    <Fragment key={key}>
                      {drawLine(
                        entry,
                        { index, measure: virtualizer.measureElement },
                        renderGroup,
                        renderRow
                      )}
                    </Fragment>
                  );
                })
              ) : (
                <EveryLine
                  columns={table.options.columns}
                  displayRows={displayRows}
                  renderGroup={renderGroup}
                  renderRow={renderRow}
                  shown={table
                    .getVisibleLeafColumns()
                    .map((column) => column.id)
                    .join("\n")}
                />
              )}
              {last ? (
                <tr aria-hidden style={{ height: virtualizer.getTotalSize() - last.end }} />
              ) : null}
            </tbody>
          </table>
        </ViewportAnchor>
        {table.getFilteredRowModel().rows.length === 0 ? (
          <p className={`p-6 text-center text-sm ${textMutedOnCanvas}`}>{empty}</p>
        ) : null}
      </div>

      {pager === undefined ? null : (
        <Pager {...pager} noun={noun} pagerRef={layout.pagerRef} size={size} table={table} />
      )}
    </>
  );
}

export interface DataTableCellsProps<Row> {
  readonly row: TableRow<Row>;
  /** Anything one cell takes beyond the shared ones, by the caller's own rule: the project
   *  List indents the first cell of a row inside a group. */
  readonly cellClass?: (cell: Cell<Row, unknown>) => string;
  /** What a row the caller is pointing at is painted with — an action's answer, a row just
   *  moved. A pinned cell takes it in place of the surface it covers the scrolled cells with,
   *  so a painted row is painted to its left edge rather than from the first scrolling column.
   *  A row given none paints nothing and its pinned cells keep the surface. */
  readonly highlight?: string;
  /** What the trailing action cell holds. Every row of a table with a trailing head cell
   *  (`DataTable`'s `trailingWidth`) gives this — `null` where that row has no action — so the
   *  rows carry as many cells as the head; a row given nothing at all draws no cell. */
  readonly trailing?: ReactNode;
}

/**
 * The cells of one row: each visible column at its own width, the pinned ones held at the box's
 * left edge in the order they are pinned, and the caller's trailing action cell after them.
 * The caller draws the `<tr>` itself — its accessible name, its own data attributes,
 * `data-index` and `ref={measure}` — and gives the cells what only it knows.
 */
export function DataTableCells<Row>({
  cellClass,
  highlight,
  row,
  trailing,
}: DataTableCellsProps<Row>): ReactNode {
  return (
    <>
      {row.getVisibleCells().map((cell) => {
        const pinned = cell.column.getIsPinned() === "left";
        return (
          <td
            className={`overflow-hidden border-b px-2 py-2 ${borderDefault} ${pinned ? `sticky z-10 ${highlight ?? surfaceBg}` : ""} ${drawsPinnedDivider(cell.column, trailing !== undefined) ? "border-r" : ""} ${cellClass?.(cell) ?? ""}`}
            key={cell.id}
            style={{
              width: cell.column.getSize(),
              left: pinned ? cell.column.getStart("left") : undefined,
            }}
          >
            {flexRender(cell.column.columnDef.cell, cell.getContext())}
          </td>
        );
      })}
      {trailing === undefined ? null : (
        <td className={`border-b px-2 py-2 text-right ${borderDefault}`}>{trailing}</td>
      )}
    </>
  );
}

export interface DataTableGroupRowProps {
  /** How many of the table's columns the heading's line spans. */
  readonly columns: number;
  readonly expanded: boolean;
  /** What the toggle shows beside its chevron: a node, not a string, so a heading can carry a
   *  count, a state's own colour or a word the caller draws for its column's values. */
  readonly heading: ReactNode;
  readonly index: number;
  /** The toggle's accessible name, which says what opens and closes and what is under it. */
  readonly label: string;
  readonly measure: (element: Element | null) => void;
  readonly onToggle: () => void;
  /** What is drawn beside the heading: the group's own actions, a strip of its rows by state, a
   *  link to what the group stands for. */
  readonly slot?: ReactNode;
  /** How wide the strip that stays at the box's left edge is drawn, so a heading is readable
   *  wherever the reader has scrolled sideways to. */
  readonly width: number;
}

/**
 * One group's heading: the line that spans the table's columns, with the toggle that opens and
 * closes the group, the caller's heading beside the chevron and the caller's slot beside that.
 * It stays at the box's left edge while the columns scroll under it. The line carries
 * `HAND_OFF_CONTAINER`, so the table's hand-off counts it as a row, and no caller's row attribute,
 * and `data-index`, which its element keeps once it has left the table: a focus it took away with
 * it goes to the heading line now at that place (`headingAtPlace`).
 */
export function DataTableGroupRow({
  columns,
  expanded,
  heading,
  index,
  label,
  measure,
  onToggle,
  slot,
  width,
}: DataTableGroupRowProps): ReactNode {
  return (
    <tr {...HAND_OFF_CONTAINER} className={surfaceMutedBg} data-index={index} ref={measure}>
      <td className="px-2 py-2" colSpan={columns}>
        <div
          className="sticky left-0 flex flex-wrap items-center gap-x-4 gap-y-1"
          style={{ width }}
        >
          <button
            aria-expanded={expanded}
            aria-label={label}
            className={`flex min-w-0 items-center gap-2 text-left font-semibold ${textPrimaryOnCanvas}`}
            onClick={onToggle}
            type="button"
          >
            <span className={`w-4 ${textMutedOnSurfaceMuted}`}>{expanded ? "▾" : "▸"}</span>
            {heading}
          </button>
          {slot}
        </div>
      </td>
    </tr>
  );
}
