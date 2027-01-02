import { Button, type ButtonProps } from "@legion/design/ui";
import type { ColumnDef, VisibilityState } from "@tanstack/react-table";
import {
  Children,
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { useKeymap } from "../hooks/keymap";
import { useFocusHandOff } from "../hooks/useFocusHandOff";
import { useRetriedRead } from "../hooks/useRetriedRead";
import { type TableAddressGrammar, useTableAddress } from "../lib/page-address";
import { textMutedOnCanvas } from "../theme/classes";
import { linkHoverText, textPrimaryOnCanvas, textSecondaryOnCanvas } from "../theme/shell-classes";
import type { BarActionProps } from "./BarAction";
import {
  DataTable,
  type DataTableModel,
  type DataTableNames,
  DataTableRow,
  type RowNoun,
  type TableLine,
  useDataTable,
} from "./DataTable";
import { armHeldClick } from "./held-press";
import { ListGroupRow } from "./list/ListFrame";
import type { PagerOptions } from "./Pager";
import { PAGE_SIZES } from "./page-sizes";
import { QueryError, type QueryErrorProps } from "./QueryError";
import type { SegmentedControlProps } from "./SegmentedControl";
import { TableToolbar } from "./TableToolbar";
import {
  type ColumnsAddress,
  columnDefs,
  columnsAddress,
  columnsById,
  compareHeadings,
  type DrawnColumn,
  facetCounts,
  headingOf,
  phoneHidden,
  type TableColumn,
  tableLayout,
} from "./table-columns";
import { type LayoutColumns, type TableLayoutModel, useTableLayout } from "./table-layout";

export interface ListTableOptions<Row> {
  readonly acts?: number;
  readonly address: ColumnsAddress;
  readonly allRows?: number;
  readonly columns: readonly DrawnColumn<Row>[];
  readonly fills: string;
  readonly getRowId: (row: Row) => string;
  readonly id: string;
  readonly many: string;
  readonly matches: (row: Row, search: string) => boolean;
  readonly one: string;
  readonly pageKeys?: boolean;
  readonly pageScrolls?: boolean;
}

export interface ListTableKind<Row> {
  readonly acts: number;
  readonly byId: ReadonlyMap<string, TableColumn<Row>>;
  readonly defs: ColumnDef<Row>[];
  readonly fills: string;
  readonly getRowId: (row: Row) => string;
  readonly grammar: TableAddressGrammar;
  readonly id: string;
  readonly layout: LayoutColumns;
  readonly matches: (row: Row, search: string) => boolean;
  readonly names: DataTableNames;
  readonly noun: RowNoun;
  readonly pageKeys: boolean;
  readonly pageScrolls: boolean;
  readonly pager: PagerOptions;
  readonly phoneHidden: VisibilityState;
}

export function listTable<Row>({
  acts = 0,
  address,
  allRows,
  columns,
  fills,
  getRowId,
  id,
  many,
  matches,
  one,
  pageKeys = true,
  pageScrolls = false,
}: ListTableOptions<Row>): ListTableKind<Row> {
  const byId = columnsById<Row>(columns);
  const mark = `data-${one.replaceAll(" ", "-")}`;
  const names: DataTableNames = {
    groupAttribute: `${mark}-group`,
    keymap: {
      moveFrom: pageKeys ? "page" : "row",
      next: { id: `${id}-next`, keys: "j", label: `Next ${one}` },
      open: { id: `${id}-open`, keys: "o", label: `Open ${one}` },
      openOnEnter: { id: `${id}-open-enter`, keys: "Enter", label: `Open the focused ${one}` },
      previous: { id: `${id}-previous`, keys: "k", label: `Previous ${one}` },
      scope: "project",
    },
    linkAttribute: `${mark}-link`,
    rowAttribute: `${mark}-row`,
  };
  return {
    acts,
    byId,
    defs: columnDefs(columns, byId),
    fills,
    getRowId,
    grammar: columnsAddress(columns, address),
    id,
    layout: { ...tableLayout(columns, fills, names.rowAttribute), fills, trailing: acts },
    matches,
    names,
    noun: {
      group: { many: "groups", one: "group" },
      line: { many: "rows", one: "row" },
      many,
      one,
    },
    pageKeys,
    pageScrolls,
    pager: {
      allRows,
      pageSizes: address.pageSizes ?? PAGE_SIZES,
      testId: `${id}-table-pager`,
    },
    phoneHidden: phoneHidden(columns),
  };
}

const NO_COUNTS: ReadonlyMap<string, number> = new Map();

export interface ListTableModel<Row> {
  readonly compact: boolean;
  readonly filterCounts: ReadonlyMap<string, number>;
  readonly layout: TableLayoutModel;
  readonly model: DataTableModel<Row>;
  readonly openFilter: string | undefined;
  readonly setOpenFilter: (id: string | undefined) => void;
}

export function useListTable<Row>(
  kind: ListTableKind<Row>,
  rows: readonly Row[] | undefined,
  drawsActs = true
): ListTableModel<Row> {
  const { params, view, setFilters, setGrouping, setPagination, setSearch, setSorting } =
    useTableAddress(kind.grammar);
  const columns = useMemo(
    () => (drawsActs ? kind.layout : { ...kind.layout, trailing: 0 }),
    [drawsActs, kind]
  );
  const stored = useTableLayout(`dispatch.project-table.${kind.id}`, columns);
  const { compact } = stored.responsive;
  const visibility = useMemo(
    () => (compact ? { ...stored.visibility, ...kind.phoneHidden } : stored.visibility),
    [compact, kind, stored.visibility]
  );
  const layout = { ...stored, visibility };
  const [openFilter, setOpenFilter] = useState<string>();
  const items = useMemo(() => [...(rows ?? [])], [rows]);
  const model = useDataTable<Row>({
    columns: kind.defs,
    getRowId: kind.getRowId,
    groupOrder: {
      compare: (id, a, b) => compareHeadings(kind.byId, id, a, b),
      heading: (id, row) => headingOf(kind.byId, id, row),
    },
    layout,
    names: kind.names,
    onColumnFiltersChange: setFilters,
    onGlobalFilterChange: setSearch,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows: items,
    search: {
      column: kind.fills,
      filterFn: (row, _id, search: string) => kind.matches(row.original, search),
    },
    state: {
      columnFilters: view.filters,
      globalFilter: view.search,
      grouping: view.grouping,
      pagination: { pageIndex: view.page, pageSize: view.pageSize },
      sorting: view.sorting,
    },
    viewKey: params.toString(),
  });
  const { table } = model;
  const lastPage = Math.max(0, table.getPageCount() - 1);
  useEffect(() => {
    if (rows !== undefined && view.page > lastPage) table.setPageIndex(lastPage);
  }, [lastPage, rows, table, view.page]);
  const filterCounts = useMemo(
    () =>
      openFilter === undefined
        ? NO_COUNTS
        : facetCounts(items, kind.byId, openFilter, view.filters, view.search, kind.matches),
    [items, kind, openFilter, view.filters, view.search]
  );
  return { compact, filterCounts, layout, model, openFilter, setOpenFilter };
}

export function ListTableGroup<Row>({
  columns,
  group: { continued = false, row, shown },
  index,
  measure,
  noun,
  width,
}: Extract<TableLine<Row>, { readonly row?: undefined }> & {
  readonly columns: number;
  readonly noun: RowNoun;
  readonly width: number;
}): ReactNode {
  const heading = String(row.groupingValue ?? "");
  const leaves = row.getLeafRows().filter((leaf) => !leaf.getIsGrouped()).length;
  const counted = `${leaves} ${leaves === 1 ? noun.one : noun.many}`;
  const count = (shown ?? leaves) === leaves ? counted : `${shown} of ${counted}`;
  return (
    <ListGroupRow
      columns={columns}
      continued={continued}
      count={count}
      expanded={row.getIsExpanded()}
      form="table"
      index={index}
      label={`${row.getIsExpanded() ? "Collapse" : "Expand"} ${heading}, ${count}${continued ? ", continued" : ""}`}
      measure={measure}
      onToggle={row.getToggleExpandedHandler()}
      title={heading}
      width={Math.max(180, width - 20)}
    />
  );
}

export interface RowAct {
  readonly attributes?: Readonly<Record<string, string>>;
  readonly label: string;
  readonly name: string;
  readonly onPress: (opener: HTMLElement) => void;
  readonly pending?: boolean;
  readonly refused?: ButtonProps["refused"];
}

function RowActs({ acts }: { readonly acts: readonly RowAct[] }): ReactNode {
  return acts.map(({ attributes, label, name, onPress, pending, refused }) => (
    <Button
      {...attributes}
      aria-label={name}
      key={name}
      onClick={(event) => {
        armHeldClick(event);
        onPress(event.currentTarget);
      }}
      pending={pending}
      refused={refused}
      variant="row"
    >
      {label}
    </Button>
  ));
}

interface RowPlace {
  readonly acts: readonly RowAct[];
  readonly compact: boolean;
  readonly link: Readonly<Record<string, string>>;
}

const RowPlaceContext = createContext<RowPlace | null>(null);

function useRowPlace(): RowPlace {
  const place = useContext(RowPlaceContext);
  if (place === null) throw new Error("a cell of a list table is drawn outside it");
  return place;
}

export function NameCell({
  facts,
  muted = false,
  name,
  to,
}: {
  readonly facts: readonly ReactNode[];
  readonly muted?: boolean;
  readonly name: string;
  readonly to?: string;
}): ReactNode {
  const { acts, compact, link } = useRowPlace();
  const words = (
    <span className={`block break-words ${muted ? textMutedOnCanvas : textPrimaryOnCanvas}`}>
      {name}
    </span>
  );
  const under = compact ? (
    <span className={`mt-1 block break-words text-xs ${textSecondaryOnCanvas}`}>
      {Children.toArray(facts).flatMap((fact, at) => (at === 0 ? [fact] : [" · ", fact]))}
    </span>
  ) : null;
  const first =
    to === undefined ? (
      <div className="min-w-0 flex-1">{words}</div>
    ) : (
      <Link
        aria-label={name}
        className={`flex! min-w-0 flex-1 flex-col items-stretch! any-pointer-coarse:-my-2 any-pointer-coarse:-ml-2 any-pointer-coarse:min-h-11 any-pointer-coarse:py-2 any-pointer-coarse:pl-2 ${linkHoverText}`}
        to={to}
        {...link}
      >
        {words}
        {under}
      </Link>
    );
  return (
    <>
      <div className="flex min-w-0 items-start gap-2">
        {first}
        {compact && acts.length > 0 ? (
          <div className="-mt-2 -mr-2 -mb-1 flex shrink-0 not-any-pointer-coarse:md:-mt-1 any-pointer-coarse:min-h-11 any-pointer-coarse:items-center">
            <RowActs acts={acts} />
          </div>
        ) : null}
      </div>
      {to === undefined ? under : null}
    </>
  );
}

export function FactCell({
  children,
  numeric = false,
}: {
  readonly children: ReactNode;
  readonly numeric?: boolean;
}): ReactNode {
  return (
    <span
      className={`block break-words ${numeric ? "text-right tabular-nums" : ""} ${textSecondaryOnCanvas}`}
    >
      {children}
    </span>
  );
}

export interface ListTableRead {
  readonly error: unknown;
  readonly errorUpdateCount: number;
  readonly isError: boolean;
  readonly refetch: () => Promise<unknown>;
}

export function ListTable<Row>({
  actions,
  acts,
  children,
  empty,
  kind,
  label,
  read,
  rowLabel,
  rows,
  segments,
}: {
  readonly actions?: readonly BarActionProps[];
  readonly acts?: (row: Row) => readonly RowAct[];
  readonly children?: ReactNode;
  readonly empty: string;
  readonly kind: ListTableKind<Row>;
  readonly label: string;
  readonly read: ListTableRead;
  readonly rowLabel: (row: Row) => string;
  readonly rows: readonly Row[] | undefined;
  readonly segments?: SegmentedControlProps;
}): ReactNode {
  const { compact, filterCounts, layout, model, openFilter, setOpenFilter } = useListTable(
    kind,
    rows,
    acts !== undefined
  );
  const { names, noun } = kind;
  const searchRef = useRef<HTMLInputElement>(null);
  useKeymap(
    "project",
    kind.pageKeys
      ? [
          {
            effect: "moves the reader",
            id: `${kind.id}-search`,
            keys: "f",
            label: `Search ${noun.many}`,
            run: () => searchRef.current?.focus(),
          },
        ]
      : []
  );
  const { retry, retrying } = useRetriedRead(read);
  const retryRef = useFocusHandOff(() => layout.scrollRef.current);
  const unread = rows === undefined;
  const failure = `Could not ${unread ? "load" : "refresh"} ${noun.many}.`;
  const failed: QueryErrorProps | undefined =
    read.isError || retrying
      ? {
          error: read.error,
          failure: read.errorUpdateCount,
          message: failure,
          onRetry: retry,
          retryName: `Retry loading ${noun.many}`,
          retryRef,
          retrying,
        }
      : undefined;
  const drawnActs = compact ? undefined : acts;
  const trailing = drawnActs === undefined ? 0 : kind.acts;
  const link = { [names.linkAttribute]: "" };
  return (
    <section aria-label={label} className="space-y-3">
      <div className="space-y-3" ref={layout.attachAbove}>
        <TableToolbar
          actions={actions}
          searchHint={kind.pageKeys && !compact ? "f" : undefined}
          searchLabel={`Search ${noun.many}`}
          searchRef={searchRef}
          segments={segments}
          table={model.table}
        />
        {unread || failed === undefined ? null : <QueryError {...failed} />}
        {children}
      </div>
      <DataTable
        empty={unread ? `Loading ${noun.many}…` : empty}
        failed={unread ? failed : undefined}
        filterCounts={filterCounts}
        fitRows={!unread}
        label={`${label} table`}
        model={model}
        noun={noun}
        onOpenFilterChange={setOpenFilter}
        openFilter={openFilter}
        pager={kind.pager}
        pageScrolls={kind.pageScrolls}
        scrollTestId={`${kind.id}-table-scroll`}
        size="compact"
        trailingWidth={trailing}
        unread={unread && failed !== undefined ? failure : undefined}
        waits={unread ? `once the ${noun.many} are in` : undefined}
      >
        {({ group, index, measure, row }) => {
          if (row === undefined)
            return (
              <ListTableGroup
                columns={model.table.getVisibleLeafColumns().length + (trailing === 0 ? 0 : 1)}
                group={group}
                index={index}
                measure={measure}
                noun={noun}
                width={layout.boxWidth}
              />
            );
          const rowActs = acts?.(row.original) ?? [];
          return (
            <RowPlaceContext.Provider value={{ acts: rowActs, compact, link }}>
              <DataTableRow
                aria-label={rowLabel(row.original)}
                index={index}
                measure={measure}
                row={row}
                {...{
                  [names.groupAttribute]: row.getParentRow()?.id ?? "ungrouped",
                  [names.rowAttribute]: row.id,
                }}
              >
                {drawnActs === undefined ? undefined : (
                  <div className="flex justify-end not-any-pointer-coarse:-my-1 not-any-pointer-coarse:max-md:-my-2">
                    <RowActs acts={rowActs} />
                  </div>
                )}
              </DataTableRow>
            </RowPlaceContext.Provider>
          );
        }}
      </DataTable>
    </section>
  );
}
