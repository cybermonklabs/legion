import { SortButton } from "@legion/design/ui";
import {
  type Cell,
  type Column,
  type ColumnDef,
  type ColumnFiltersState,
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
import {
  type ComponentPropsWithoutRef,
  type ReactNode,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { putTheBoxAt } from "../lib/readers-place";
import { tableResizeActive, tableResizeHover, textMutedOnCanvas } from "../theme/classes";
import { borderDefault, surfaceBg, textSecondaryOnCanvas } from "../theme/shell-classes";
import { ColumnFilter } from "./ColumnFilter";
import { CONTROL, type ControlSize } from "./control-names";
import { ARM_ON_PRESS, focusableIn, inSightNow, landNearest, useFocusPlace } from "./focus-place";
import {
  type FrameWindow,
  HAND_OFF_CONTAINER_ATTRIBUTE,
  ListFrame,
  useFrameWindow,
  WindowRows,
} from "./list/ListFrame";
import { listRow } from "./list/list-row";
import { WINDOW_OVERSCAN } from "./list/overscan";
import { Pager, type PagerOptions } from "./Pager";
import { type FocusRow, type RowKeymap, useRowKeymap } from "./table-keys";
import { reorder, type TableLayoutModel } from "./table-layout";
import { ViewportAnchor } from "./ViewportAnchor";

export { flexRender, getCoreRowModel, getFilteredRowModel, getSortedRowModel, useReactTable };

const EMPTY_COUNTS: ReadonlyMap<string, number> = new Map();
const NO_SELECTION: RowSelectionState = {};
const NONE_UNLOADED: readonly string[] = [];

export interface GroupOrder<Row> {
  readonly compare: (columnId: string, a: string, b: string) => number;
  readonly heading: (columnId: string, row: Row) => string;
}

export interface DataTableState {
  readonly sorting: SortingState;
  readonly grouping: GroupingState;
  readonly columnFilters: ColumnFiltersState;
  readonly globalFilter: string;
  readonly pagination: PaginationState;
}

export interface DataTableNames {
  readonly rowAttribute: string;
  readonly groupAttribute: string;
  readonly linkAttribute: string;
  readonly keymap: RowKeymap;
}

export interface DataTableOptions<Row> {
  readonly rows: Row[];
  readonly columns: ColumnDef<Row>[];
  readonly getRowId: (row: Row) => string;
  readonly layout: TableLayoutModel;
  readonly names: DataTableNames;
  readonly state: DataTableState;
  readonly onSortingChange: OnChangeFn<SortingState>;
  readonly onGroupingChange: OnChangeFn<GroupingState>;
  readonly onColumnFiltersChange: OnChangeFn<ColumnFiltersState>;
  readonly onGlobalFilterChange: (search: string) => void;
  readonly onPaginationChange: OnChangeFn<PaginationState>;
  readonly viewKey: string;
  readonly rowHeight?: number;
  readonly selection?: {
    readonly state: RowSelectionState;
    readonly onChange: OnChangeFn<RowSelectionState>;
    readonly onMark?: (key: string) => void;
  };
  readonly search?: { readonly column: string; readonly filterFn: FilterFn<Row> };
  readonly groupOrder?: GroupOrder<Row>;
  readonly serverPage?: { readonly rowCount: number };
  /**
   * Draws every row of the page, not only those near the view. For a row whose renderer draws more
   * than one `<tr>`: the window measures the first only, so its spacers would be too short.
   */
  readonly everyRow?: boolean;
}

export interface DisplayRow<Row> {
  readonly row: TableRow<Row>;
  readonly continued?: boolean;
  readonly shown?: number;
}

export interface DataTableModel<Row> {
  readonly table: Table<Row>;
  readonly layout: TableLayoutModel;
  readonly displayRows: readonly DisplayRow<Row>[];
  readonly virtualizer: FrameWindow;
  readonly anchorEnabled: () => boolean;
  readonly focusRow: FocusRow;
  readonly names: DataTableNames;
}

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

export function useDataTable<Row>({
  columns,
  getRowId,
  everyRow = false,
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
  serverPage,
  state,
  viewKey,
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
      columnSizing: layout.responsive.sizing,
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
    onGlobalFilterChange: (updater) =>
      onGlobalFilterChange(functionalUpdate<string>(updater, state.globalFilter)),
    onExpandedChange: setExpanded,
    onRowSelectionChange: selection?.onChange,
    globalFilterFn: search?.filterFn,
    getColumnCanGlobalFilter: (column) => column.id === search?.column,
    enableRowSelection: selection === undefined ? false : (row) => !row.getIsGrouped(),
    autoResetPageIndex: false,
    manualFiltering: serverPage !== undefined,
    manualPagination: serverPage !== undefined,
    rowCount: serverPage?.rowCount,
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

  const pageRows = table.getRowModel().rows;
  const continued =
    pageRows[0] !== undefined && !pageRows[0].getIsGrouped()
      ? pageRows[0].getParentRow()
      : undefined;
  const onThisPage = new Map<string, number>();
  const leafIds: string[] = [];
  for (const row of pageRows)
    if (!row.getIsGrouped()) {
      leafIds.push(row.id);
      const group = row.getParentRow()?.id;
      if (group !== undefined) onThisPage.set(group, (onThisPage.get(group) ?? 0) + 1);
    }
  const displayRows: DisplayRow<Row>[] = [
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
  const pageRowIds = leafIds.join("\n");
  const { setPageRows } = layout;
  useLayoutEffect(() => {
    setPageRows(pageRowIds === "" ? [] : pageRowIds.split("\n"));
  }, [pageRowIds, setPageRows]);
  const virtualizer = useFrameWindow({
    count: displayRows.length,
    estimateSize: (index) => (displayRows[index]?.row.getIsGrouped() ? 48 : rowHeight),
    getItemKey: (index) =>
      `${displayRows[index]?.continued ? "continued-" : ""}${displayRows[index]?.row.id}`,
    overscan: everyRow ? displayRows.length : WINDOW_OVERSCAN,
    scroller: layout.scrollRef,
  });

  const focusRow = useRowKeymap({
    displayRows,
    keymap: names.keymap,
    landNearest: (element, from) => {
      const box = layout.scrollRef.current;
      if (box === null) return;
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
    virtualizer,
  };
}

export interface LineProps {
  readonly index: number;
  readonly measure: (element: Element | null) => void;
}

export type TableLine<Row> = LineProps &
  (
    | { readonly group: DisplayRow<Row>; readonly row?: undefined }
    | { readonly group?: undefined; readonly row: TableRow<Row> }
  );

export function drawsPinnedDivider<Row>(column: Column<Row, unknown>, trailing: boolean): boolean {
  return (
    column.getIsPinned() === "left" &&
    column.getIsLastColumn("left") &&
    (trailing || !column.getIsLastColumn())
  );
}

export type ColumnFilterRenderer<Row> = (props: {
  readonly column: Column<Row, unknown>;
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly waits?: string;
}) => ReactNode;

export interface Noun {
  readonly one: string;
  readonly many: string;
}

export interface RowNoun extends Noun {
  readonly group: Noun;
  readonly line: Noun;
}

export interface DataTableProps<Row> {
  readonly children: (line: TableLine<Row>) => ReactNode;
  readonly model: DataTableModel<Row>;
  readonly label: string;
  readonly scrollTestId: string;
  readonly empty: string;
  readonly openFilter: string | undefined;
  readonly onOpenFilterChange: (id: string | undefined) => void;
  readonly filterCounts: ReadonlyMap<string, number>;
  readonly filterCounted?: boolean | ((column: string, value: string) => boolean);
  readonly filterLoading?: string;
  readonly filterUnloaded?: ReadonlyMap<string, readonly string[]>;
  readonly noun: RowNoun;
  readonly pager?: PagerOptions;
  readonly size?: ControlSize;
  readonly renderFilter?: ColumnFilterRenderer<Row>;
  readonly fillColumn?: string;
  readonly stackColumns?: readonly string[];
  readonly sortOnlyOnPhone?: string;
  readonly fitRows?: boolean;
  readonly trailingWidth?: number;
  readonly leaving?: (id: string) => boolean;
  readonly reading?: string;
  readonly unread?: string;
  readonly waits?: string;
}

function touchPadding<TData>(column: Column<TData, unknown>): string {
  return column.columnDef.meta?.fillsByTouch === true ? "any-pointer-coarse:p-0" : "";
}

function TableHeaderCell<TData>({
  compact,
  divider,
  dragColumn,
  fills,
  header,
  openFilter,
  order,
  renderFilter,
  setDragColumn,
  setOpenFilter,
  setOrder,
  sortOnly,
  stacked,
  waits,
}: {
  compact: boolean;
  divider: boolean;
  dragColumn: string | undefined;
  fills: boolean;
  header: Header<TData, unknown>;
  openFilter: string | undefined;
  order: readonly string[];
  renderFilter: ColumnFilterRenderer<TData>;
  setDragColumn: (id: string | undefined) => void;
  setOpenFilter: (id: string | undefined) => void;
  setOrder: (next: string[]) => void;
  sortOnly: boolean;
  stacked: boolean;
  waits: string | undefined;
}): ReactNode {
  const column = header.column;
  const pinned = column.getIsPinned() === "left";
  const { numeric = false, wrap = numeric } = (compact ? undefined : column.columnDef.meta) ?? {};
  const direction = column.getIsSorted();
  const sorted = direction === false ? undefined : direction === "asc" ? "ascending" : "descending";
  const filters = column.getCanFilter() && !sortOnly;
  return (
    <th
      aria-sort={sorted}
      // biome-ignore lint/plugin/literal-style: these layers are the table's own, below every design layer: the head lies over the rows, and its pinned headings over the rest of it
      className={`sticky top-0 border-b px-1 py-2 pr-2 text-left align-middle text-xs font-semibold md:px-2 ${borderDefault} ${surfaceBg} ${textSecondaryOnCanvas} ${pinned ? "z-30" : "z-20"} ${divider ? "border-r" : ""} ${filters && column.getCanResize() ? "xl:any-pointer-coarse:pr-4" : ""} ${touchPadding(column)}`}
      data-column={column.id}
      onDragOver={(event) => {
        if (dragColumn !== undefined && !pinned) event.preventDefault();
      }}
      onDrop={() => {
        if (dragColumn === undefined || pinned || dragColumn === column.id) return;
        setOrder(reorder(order, dragColumn, column.id));
        setDragColumn(undefined);
      }}
      style={{
        width: fills ? undefined : header.getSize(),
        left: pinned ? column.getStart("left") : undefined,
      }}
    >
      <span
        className={`flex ${numeric ? "justify-end" : "justify-between"} ${stacked ? "flex-col items-center any-pointer-coarse:gap-1 md:any-pointer-coarse:gap-2" : "items-center gap-0 md:gap-1 xl:any-pointer-coarse:gap-2"}`}
      >
        {column.getCanSort() ? (
          <SortButton
            align={numeric ? "end" : "start"}
            draggable={!pinned}
            onClick={column.getToggleSortingHandler()}
            onDragEnd={() => setDragColumn(undefined)}
            onDragStart={() => setDragColumn(column.id)}
            sorted={sorted}
            title={`Sort${typeof column.columnDef.header === "string" ? ` by ${column.columnDef.header}` : ""}${waits === undefined ? "" : ` ${waits}`} (shift-click to add a second sort)${pinned ? "" : "; drag to move the column"}`}
            wrap={numeric || wrap}
          >
            {flexRender(column.columnDef.header, header.getContext())}
          </SortButton>
        ) : (
          flexRender(column.columnDef.header, header.getContext())
        )}
        {filters
          ? renderFilter({
              column,
              onOpenChange: (open) => setOpenFilter(open ? column.id : undefined),
              open: openFilter === column.id,
              waits,
            })
          : null}
      </span>
      {column.getCanResize() ? (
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

export function DataTable<Row>({
  children,
  empty,
  fillColumn,
  filterCounted,
  filterCounts,
  filterLoading,
  filterUnloaded,
  fitRows = false,
  label,
  leaving,
  model,
  noun,
  onOpenFilterChange,
  openFilter,
  pager,
  reading,
  renderFilter,
  scrollTestId,
  size = "comfortable",
  sortOnlyOnPhone,
  stackColumns,
  trailingWidth = 0,
  unread,
  waits,
}: DataTableProps<Row>): ReactNode {
  const { displayRows, layout, names, table, virtualizer } = model;
  const body = useRef<HTMLTableSectionElement>(null);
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
  const columnOrder = table.getAllLeafColumns().map((column) => column.id);
  const filled = table
    .getVisibleLeafColumns()
    .some((column) => column.id === fillColumn && !column.getIsPinned());
  const headerGroups = table.getHeaderGroups();
  useLayoutEffect(() => {
    for (const line of body.current?.children ?? []) {
      const index = line.getAttribute("data-index");
      if (index === null) continue;
      const place = String(headerGroups.length + Number(index) + 1);
      if (line.getAttribute("aria-rowindex") !== place) line.setAttribute("aria-rowindex", place);
    }
  });
  const drawFilter: ColumnFilterRenderer<Row> =
    renderFilter ??
    (({ column, onOpenChange, open, waits: waiting }) => (
      <ColumnFilter
        column={column}
        counted={
          typeof filterCounted === "function"
            ? (value) => filterCounted(column.id, value)
            : filterCounted
        }
        counts={column.id === openFilter ? filterCounts : EMPTY_COUNTS}
        loading={column.id === openFilter ? filterLoading : undefined}
        noun={noun}
        onOpenChange={onOpenChange}
        open={open}
        size={size}
        unloaded={filterUnloaded?.get(column.id) ?? NONE_UNLOADED}
        waits={waiting}
      />
    ));

  return (
    <>
      <ListFrame
        box={{
          className: `min-w-0 overflow-auto rounded-lg border ${borderDefault}`,
          "data-control": CONTROL.dataTable,
          "data-testid": scrollTestId,
          element: "div",
          ref: layout.attachBox,
          style: {
            overflowAnchor: "none",
            height: fitRows ? undefined : layout.boxHeight,
            maxHeight: fitRows ? layout.boxHeight : undefined,
            // biome-ignore lint/plugin/literal-style: a measured height, not a gap: a row that the browser or the row keys scroll into view stops below a sticky head of one line, which at the usual text size is 49 px high, or 61 px in a window under 768 px
            scrollPaddingTop: 64,
          },
          tabIndex: -1,
        }}
      >
        <ViewportAnchor
          className="w-max min-w-full"
          enabled={model.anchorEnabled}
          group={names.groupAttribute}
          item={names.rowAttribute}
          leaving={leaving}
          scroller={layout.scrollRef}
        >
          <table
            aria-label={label}
            aria-rowcount={headerGroups.length + displayRows.length}
            className="table-fixed border-separate border-spacing-0 text-sm"
            style={{
              minWidth: filled ? "100%" : undefined,
              width: table.getTotalSize() + trailingWidth,
            }}
          >
            <thead>
              {headerGroups.map((group, index) => (
                <tr aria-rowindex={index + 1} key={group.id}>
                  {group.headers.map((header) => (
                    <TableHeaderCell
                      compact={layout.responsive.compact}
                      divider={drawsPinnedDivider(header.column, trailingWidth > 0)}
                      dragColumn={dragColumn}
                      fills={filled && header.column.id === fillColumn}
                      header={header}
                      key={header.id}
                      openFilter={openFilter}
                      order={columnOrder}
                      renderFilter={drawFilter}
                      setDragColumn={setDragColumn}
                      setOpenFilter={onOpenFilterChange}
                      setOrder={layout.setOrder}
                      sortOnly={layout.responsive.compact && header.column.id === sortOnlyOnPhone}
                      stacked={
                        layout.responsive.compact &&
                        stackColumns?.includes(header.column.id) === true
                      }
                      waits={waits}
                    />
                  ))}
                  {trailingWidth === 0 ? null : (
                    <th
                      // biome-ignore lint/plugin/literal-style: this layer orders the table's own parts: the head lies over the rows
                      className={`sticky top-0 z-20 border-b ${borderDefault} ${surfaceBg}`}
                      style={{ width: trailingWidth }}
                    />
                  )}
                </tr>
              ))}
            </thead>
            <tbody {...ARM_ON_PRESS} onFocus={noteFocus} ref={body}>
              <WindowRows spacer="tr" window={virtualizer}>
                {(index, measure) => {
                  const entry = displayRows[index];
                  if (entry === undefined) return null;
                  return entry.row.getIsGrouped()
                    ? children({ group: entry, index, measure })
                    : children({ index, measure, row: entry.row });
                }}
              </WindowRows>
            </tbody>
          </table>
        </ViewportAnchor>
        {table.getFilteredRowModel().rows.length === 0 ? (
          <p className={`p-6 text-center text-sm ${textMutedOnCanvas}`}>{empty}</p>
        ) : null}
      </ListFrame>

      {pager === undefined ? null : (
        <Pager
          {...pager}
          loading={waits !== undefined}
          noun={noun}
          pagerRef={layout.pagerRef}
          reading={table.getFilteredRowModel().rows.length === 0 ? undefined : reading}
          table={table}
          unread={unread}
        />
      )}
    </>
  );
}

export interface DataTableRowProps<Row>
  extends LineProps,
    Omit<ComponentPropsWithoutRef<"tr">, "className" | "tabIndex"> {
  readonly row: TableRow<Row>;
  readonly cellClass?: (cell: Cell<Row, unknown>) => string;
  readonly chosen?: boolean;
}

export function DataTableRow<Row>({
  cellClass,
  children,
  chosen = false,
  index,
  measure,
  row,
  ...props
}: DataTableRowProps<Row>): ReactNode {
  const look = listRow(chosen);
  return (
    <tr
      {...props}
      {...look}
      className={`align-top hover:*:data-pinned:bg-inherit ${look.className}`}
      data-index={index}
      ref={measure}
      tabIndex={-1}
    >
      {row.getVisibleCells().map((cell) => {
        const pinned = cell.column.getIsPinned() === "left";
        return (
          <td
            // biome-ignore lint/plugin/literal-style: this layer orders the table's own parts: a pinned cell lies over the cells that scroll under it
            className={`overflow-hidden border-b px-2 py-2 ${borderDefault} ${pinned ? `sticky z-10 ${chosen ? "bg-inherit" : surfaceBg}` : ""} ${drawsPinnedDivider(cell.column, children !== undefined) ? "border-r" : ""} ${cellClass?.(cell) ?? ""} ${touchPadding(cell.column)}`}
            data-pinned={pinned || undefined}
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
      {children === undefined ? null : (
        <td
          className={`border-b px-2 py-2 text-right any-pointer-coarse:has-[button]:h-11 ${borderDefault}`}
        >
          {children}
        </td>
      )}
    </tr>
  );
}
