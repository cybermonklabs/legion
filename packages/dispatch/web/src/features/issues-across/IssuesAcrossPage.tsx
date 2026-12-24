import {
  closestCenter,
  DndContext,
  MouseSensor,
  TouchSensor,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import type { CellContext } from "@tanstack/react-table";
import { type ReactNode, useCallback, useEffect, useLayoutEffect, useMemo, useRef } from "react";

import { api } from "../../api/client";
import type { IssueSummary } from "../../api/types";
import {
  DataTable,
  type DataTableNames,
  type DataTableState,
  flexRender,
  useDataTable,
} from "../../components/DataTable";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { IssueRow } from "../../components/list/IssueRow";
import {
  InheritedRank,
  type RankExplanation,
  type RankStackLoan,
} from "../../components/list/inherited-rank";
import { QueryError } from "../../components/QueryError";
import { ShowMore } from "../../components/ShowMore";
import { useTableLayout } from "../../components/table-layout";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { issueTableLayout, useIssueTableColumns } from "../project/issues-table-columns";
import {
  ALL_ROWS,
  buildItems,
  ISSUE_GROUP_ATTRIBUTE,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_ROW_ATTRIBUTE,
  type Item,
} from "../project/issues-table-model";
import { GroupRow } from "../project/issues-table-rows";
import { type RankDestination, useRankMove } from "../rank-move/useRankMove";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { IssuesAcrossControls } from "./IssuesAcrossControls";
import {
  acrossParams,
  type IssuesAcrossParams,
  useIssuesAcrossAddress,
} from "./issues-across-address";
import { useIssuesAcrossRank } from "./issues-across-rank";
import { distinctIssues, type IssuesAcrossPageData, listMoveCache } from "./list-move-cache";
import { RankedIssueRow } from "./RankedIssueRow";

const COLUMNS = [
  "status",
  "key",
  "title",
  "project",
  "priority",
  "labels",
  "claim",
  "created",
] as const;
const COLUMN_LAYOUT = issueTableLayout(["project"], COLUMNS, {}, 0, ["key"]);
const TABLE_NAMES: DataTableNames = {
  groupAttribute: ISSUE_GROUP_ATTRIBUTE,
  keymap: {
    next: { id: "list-next", keys: "j", label: "Next issue" },
    open: { id: "list-open", keys: "o", label: "Open issue" },
    openOnEnter: { id: "list-open-enter", keys: "Enter", label: "Open the focused issue" },
    previous: { id: "list-previous", keys: "k", label: "Previous issue" },
    scope: "project",
  },
  linkAttribute: ISSUE_LINK_ATTRIBUTE,
  rowAttribute: ISSUE_ROW_ATTRIBUTE,
};
const TABLE_STATE: DataTableState = {
  columnFilters: [],
  globalFilter: "",
  grouping: [],
  pagination: { pageIndex: 0, pageSize: ALL_ROWS },
  sorting: [],
};
const SHOWN_COLUMNS = new Set<string>(COLUMNS);
const NO_COUNTS: ReadonlyMap<string, number> = new Map();
const NO_MOVES: ReadonlySet<string> = new Set();
const ignoreTableChange = () => {};

function IssuesAcrossTable({
  move,
  moveError,
  issues,
  hasMore,
  loadingMore,
  moreError,
  onLoadMore,
  rankEntries,
  rankLoans,
  total,
  group,
  orderLabel,
  viewKey,
}: {
  move: ((intent: { key: string; destination: RankDestination }) => void) | undefined;
  moveError: string | undefined;
  issues: readonly IssueSummary[];
  hasMore: boolean;
  loadingMore: boolean;
  moreError: Error | undefined;
  onLoadMore: () => void;
  rankEntries: ReadonlyMap<string, RankExplanation>;
  rankLoans: ReadonlyMap<string, readonly RankStackLoan[]>;
  total: number;
  group: IssuesAcrossParams["group"];
  orderLabel: string;
  viewKey: string;
}): ReactNode {
  useKeymapScope("project");
  const layout = useTableLayout("dispatch-issues-across", COLUMN_LAYOUT);
  const allColumns = useIssueTableColumns(
    undefined,
    layout.responsive.compact,
    ignoreTableChange,
    COLUMN_LAYOUT,
    {}
  );
  const columns = useMemo(
    () =>
      allColumns
        .filter(({ id }) => id !== undefined && SHOWN_COLUMNS.has(id))
        .map((column) => ({
          ...column,
          ...(column.id === "title" && {
            cell: (cell: CellContext<Item, unknown>) => (
              <>
                {flexRender(column.cell, cell)}
                <InheritedRank
                  entry={rankEntries.get(cell.row.id)}
                  loans={rankLoans.get(cell.row.id) ?? []}
                />
              </>
            ),
          }),
          enableColumnFilter: false,
          enableGrouping: column.id === group,
          enableSorting: false,
        })),
    [allColumns, group, rankEntries, rankLoans]
  );
  const rows = useMemo(() => buildItems(issues, (actor) => actor.id), [issues]);
  const model = useDataTable({
    columns,
    getRowId: (row) => row.issue.key,
    layout,
    names: TABLE_NAMES,
    onColumnFiltersChange: ignoreTableChange,
    onGlobalFilterChange: ignoreTableChange,
    onGroupingChange: ignoreTableChange,
    onPaginationChange: ignoreTableChange,
    onSortingChange: ignoreTableChange,
    rows,
    state: { ...TABLE_STATE, grouping: group === undefined ? [] : [group] },
    viewKey,
  });
  const keyboardRow = useRef<{ row: HTMLElement; key: string; from: number } | null>(null);
  const focusedRow = () => {
    const row = document.activeElement?.closest<HTMLElement>(`[${ISSUE_ROW_ATTRIBUTE}]`);
    return row && layout.scrollRef.current?.contains(row) ? row : undefined;
  };
  const moveFocused = (direction: number) => {
    const row = focusedRow();
    const key = row?.getAttribute(ISSUE_ROW_ATTRIBUTE);
    if (move === undefined || row === undefined || key == null) return;
    const index = issues.findIndex((issue) => issue.key === key);
    if (index < 0 || !issues[index + direction]) return;
    keyboardRow.current = { row, key, from: index };
    move({ key, destination: (_shown, from) => from + direction });
  };
  useKeymap("project", [
    {
      effect: "moves the reader",
      id: "issues-move-down",
      keys: "Shift+J",
      label: "Move issue down",
      when: () => move !== undefined && !!focusedRow(),
      run: () => moveFocused(1),
    },
    {
      effect: "moves the reader",
      id: "issues-move-up",
      keys: "Shift+K",
      label: "Move issue up",
      when: () => move !== undefined && !!focusedRow(),
      run: () => moveFocused(-1),
    },
  ]);
  useLayoutEffect(() => {
    const waiting = keyboardRow.current;
    if (waiting === null || issues[waiting.from]?.key === waiting.key) return;
    keyboardRow.current = null;
    if (document.activeElement === waiting.row || document.activeElement === document.body) {
      model.focusRow(waiting.key);
    }
  }, [issues, model.focusRow]);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
  const dragKeys = useMemo(() => issues.map(({ key }) => key), [issues]);
  const lastDrawn = model.virtualizer.getVirtualItems().at(-1)?.index;
  useEffect(() => {
    if (
      hasMore &&
      !loadingMore &&
      moreError === undefined &&
      lastDrawn !== undefined &&
      lastDrawn >= model.displayRows.length - 20
    ) {
      onLoadMore();
    }
  }, [hasMore, lastDrawn, loadingMore, model.displayRows.length, moreError, onLoadMore]);

  const Row = move === undefined ? IssueRow<Item> : RankedIssueRow;
  return (
    <>
      <div className="mb-3" ref={layout.attachAbove}>
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {issues.length < total ? `Showing ${issues.length} of ` : ""}
          {total} {total === 1 ? "issue" : "issues"} {orderLabel}.
        </p>
      </div>
      {moveError === undefined ? null : <p role="alert">{moveError}</p>}
      <DndContext
        collisionDetection={closestCenter}
        sensors={sensors}
        onDragEnd={({ active, over }) => {
          if (move === undefined || over === null || active.id === over.id) return;
          move({
            key: String(active.id),
            destination: (shown) => shown.findIndex(({ key }) => key === over.id),
          });
        }}
      >
        <SortableContext items={dragKeys} strategy={verticalListSortingStrategy}>
          <DataTable
            empty="No matching issues."
            fillColumn="title"
            filterCounts={NO_COUNTS}
            label="Issues across projects"
            model={model}
            noun={{
              group: { one: "group", many: "groups" },
              line: { one: "row", many: "rows" },
              many: "issues",
              one: "issue",
            }}
            onOpenFilterChange={ignoreTableChange}
            openFilter={undefined}
            renderGroup={({ entry, index, measure }) => (
              <GroupRow
                busy={false}
                columns={model.table.getVisibleLeafColumns().length}
                continued={entry.continued}
                epics={[]}
                grouping={group ?? ""}
                index={index}
                measure={measure}
                onRename={ignoreTableChange}
                onStartAll={ignoreTableChange}
                row={entry.row}
                shown={entry.shown}
                viewportWidth={layout.boxWidth}
              />
            )}
            renderRow={({ index, measure, row }) => (
              <Row
                allIn={issues.length === total}
                busy={false}
                index={index}
                measure={measure}
                moved={NO_MOVES}
                onStartNext={undefined}
                row={row}
              />
            )}
            scrollTestId="issues-across-scroll"
          />
        </SortableContext>
      </DndContext>
      {moreError === undefined ? (
        <ShowMore fetching={loadingMore} hasMore={hasMore} onFetch={onLoadMore} />
      ) : (
        <QueryError
          error={moreError}
          message="Could not load more issues."
          onRetry={onLoadMore}
          retrying={loadingMore}
        />
      )}
    </>
  );
}

export function IssuesAcrossPage(): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  const [address, changeAddress] = useIssuesAcrossAddress();
  const requestFilters = useMemo(() => acrossParams(address), [address]);
  const queryKey = ["issues-across", requestFilters] as const;
  const canMove = address.group === undefined && address.sort === "rank";
  const issues = useInfiniteQuery({
    getNextPageParam: (page: IssuesAcrossPageData) => page.next_cursor,
    initialPageParam: undefined as string | undefined,
    queryKey,
    queryFn: ({ pageParam, signal }) => api.listIssuesAcross(requestFilters, pageParam, signal),
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  const { fetchNextPage } = issues;
  const client = useQueryClient();
  const { move, error: moveError, pending } = useRankMove("all", listMoveCache(client, queryKey));
  const loadMore = useCallback(() => {
    if (!pending) void fetchNextPage({ cancelRefetch: false });
  }, [fetchNextPage, pending]);
  const rows = useMemo(() => distinctIssues(issues.data), [issues.data]);
  const rankReads = useIssuesAcrossRank(issues.data?.pages ?? []);
  const rankEntries = new Map<string, RankExplanation>();
  const rankLoans = new Map<string, RankStackLoan[]>();
  for (const read of rankReads) {
    for (const entry of read.data?.order ?? []) rankEntries.set(entry.issue, entry);
    for (const loan of read.data?.stack_lending ?? []) {
      const held = rankLoans.get(loan.issue);
      if (held === undefined) rankLoans.set(loan.issue, [loan]);
      else held.push(loan);
    }
  }
  const rankError = rankReads.find((read) => read.isError);
  const total = issues.data?.pages.at(-1)?.total;

  return (
    <section className="min-w-0">
      <header className="mb-3 flex min-h-12 items-center">
        <h1 className={`text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Issues
        </h1>
      </header>
      <IssuesAcrossControls
        address={address}
        change={changeAddress}
        rows={rows}
        visibleProjects={issues.data?.pages[0]?.visible_projects}
      />
      {rankError === undefined ? null : (
        <QueryError
          error={rankError.error}
          message="Could not read delivery rank."
          onRetry={() => {
            for (const read of rankReads) if (read.isError) void read.refetch();
          }}
        />
      )}
      {issues.isError && total === undefined ? (
        <QueryError
          error={issues.error}
          message="Could not load issues."
          onRetry={() => void issues.refetch()}
          retrying={issues.isFetching}
        />
      ) : total === undefined ? (
        <LoadingSkeleton label="Loading issues" />
      ) : (
        <IssuesAcrossTable
          group={address.group}
          hasMore={issues.hasNextPage}
          issues={rows}
          loadingMore={issues.isFetchingNextPage}
          moreError={issues.isFetchNextPageError ? issues.error : undefined}
          move={canMove ? move : undefined}
          moveError={moveError}
          onLoadMore={loadMore}
          rankEntries={rankEntries}
          rankLoans={rankLoans}
          total={total}
          orderLabel={
            address.sort === "rank"
              ? "in board order"
              : `ordered by ${address.sort === "updated" ? "last update" : address.sort === "created" ? "creation" : "priority"}`
          }
          viewKey={JSON.stringify(requestFilters)}
        />
      )}
    </section>
  );
}
