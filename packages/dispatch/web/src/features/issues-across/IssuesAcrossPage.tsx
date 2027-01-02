import {
  DndContext,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, verticalListSortingStrategy } from "@dnd-kit/sortable";
import type { IssueSummary } from "@legion/contracts";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useLayoutEffect, useMemo, useRef } from "react";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import {
  DataTable,
  type DataTableNames,
  type DataTableState,
  useDataTable,
} from "../../components/DataTable";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { ShowMore } from "../../components/ShowMore";
import { useTableLayout } from "../../components/table-layout";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import { closestMatching } from "../../lib/roving";
import { dangerText, textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import {
  AllInContext,
  issueTableLayout,
  useIssueTableColumns,
} from "../project/issues-table-columns";
import {
  ALL_ROWS,
  buildItems,
  ISSUE_GROUP_ATTRIBUTE,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_ROW_ATTRIBUTE,
} from "../project/issues-table-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import {
  type IssuesAcrossPage as IssuesPage,
  issuesAcrossListKey,
  listedIssues,
  nextIssuesOffset,
} from "./issues-across-model";
import { RankedIssueRow } from "./RankedIssueRow";
import { useListMoves } from "./useListMoves";

const PAGE_SIZE = 100;
const NEAR_END_ROWS = 20;
const COLUMNS = ["status", "key", "title", "project", "labels", "claim", "created"] as const;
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
  hasMore,
  issues,
  listKey,
  loadingMore,
  moreError,
  onLoadMore,
  total,
}: {
  hasMore: boolean;
  issues: readonly IssueSummary[];
  listKey: readonly unknown[];
  loadingMore: boolean;
  moreError: Error | undefined;
  onLoadMore: () => Promise<unknown>;
  total: number;
}): ReactNode {
  useKeymapScope("project");
  const { error, move, pending } = useListMoves(listKey);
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
          enableColumnFilter: false,
          enableGrouping: false,
          enableSorting: false,
        })),
    [allColumns]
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
    state: TABLE_STATE,
    viewKey: "open-rank",
  });
  const followed = useRef<string | null>(null);
  const focusedKey = () => {
    const row = closestMatching(document.activeElement, `[${ISSUE_ROW_ATTRIBUTE}]`);
    return row !== null && layout.scrollRef.current?.contains(row)
      ? row.getAttribute(ISSUE_ROW_ATTRIBUTE)
      : null;
  };
  const moveFocused = (step: 1 | -1) => {
    const key = focusedKey();
    if (key === null) return;
    const from = issues.findIndex((issue) => issue.key === key);
    if (from < 0) return;
    followed.current = key;
    move(key, from + step);
  };
  useKeymap(TABLE_NAMES.keymap.scope, [
    {
      effect: "moves the reader",
      id: "issues-move-down",
      keys: "Shift+J",
      label: "Move issue down",
      when: () => focusedKey() !== null,
      run: () => moveFocused(1),
    },
    {
      effect: "moves the reader",
      id: "issues-move-up",
      keys: "Shift+K",
      label: "Move issue up",
      when: () => focusedKey() !== null,
      run: () => moveFocused(-1),
    },
  ]);
  const { focusRow } = model;
  useLayoutEffect(() => {
    const key = followed.current;
    if (key === null) return;
    followed.current = null;
    if (issues.some((issue) => issue.key === key)) focusRow(key, undefined, "nearest");
  }, [focusRow, issues]);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
  const dragKeys = useMemo(() => issues.map(({ key }) => key), [issues]);
  const lastDrawn = model.virtualizer.getVirtualItems().at(-1)?.index;
  const pagingBusy = loadingMore || pending;
  useEffect(() => {
    if (
      hasMore &&
      !pagingBusy &&
      moreError === undefined &&
      lastDrawn !== undefined &&
      lastDrawn >= rows.length - NEAR_END_ROWS
    ) {
      void onLoadMore();
    }
  }, [hasMore, lastDrawn, moreError, onLoadMore, pagingBusy, rows.length]);
  const allIn = issues.length === total;

  return (
    <AllInContext.Provider value={allIn}>
      <div className="mb-3" ref={layout.attachAbove}>
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {allIn ? "" : `Showing ${issues.length} of `}
          {total} {total === 1 ? "open issue" : "open issues"} in board order, across every project
          you can see. Drag an issue, or press Shift+J or Shift+K on it, to move it. Legion starts
          and merges issues in this order.
        </p>
        {error === undefined ? null : (
          <p className={`mt-2 text-sm ${dangerText}`} role="alert">
            {error}
          </p>
        )}
      </div>
      <DndContext
        collisionDetection={pointerWithin}
        onDragEnd={({ active, over }) => {
          if (over === null || active.id === over.id) return;
          move(
            String(active.id),
            issues.findIndex(({ key }) => key === over.id)
          );
        }}
        sensors={sensors}
      >
        <SortableContext items={dragKeys} strategy={verticalListSortingStrategy}>
          <DataTable
            empty="No open issues."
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
            scrollTestId="issues-across-scroll"
          >
            {({ index, measure, row }) =>
              row === undefined ? null : (
                <RankedIssueRow
                  allIn={allIn}
                  busy={false}
                  index={index}
                  measure={measure}
                  moved={NO_MOVES}
                  onStartNext={undefined}
                  row={row}
                />
              )
            }
          </DataTable>
        </SortableContext>
      </DndContext>
      {moreError === undefined ? (
        <ShowMore fetching={pagingBusy} hasMore={hasMore} onFetch={onLoadMore} />
      ) : (
        <QueryError
          error={moreError}
          message="Could not load more issues."
          onRetry={onLoadMore}
          retrying={loadingMore}
        />
      )}
    </AllInContext.Provider>
  );
}

function IssuesAcross({ viewer }: { viewer: string }): ReactNode {
  const listKey = useMemo(() => issuesAcrossListKey(viewer), [viewer]);
  const client = useQueryClient();
  useEffect(
    () => () => client.removeQueries({ exact: true, queryKey: listKey }),
    [client, listKey]
  );
  const issues = useInfiniteQuery({
    getNextPageParam: nextIssuesOffset,
    initialPageParam: 0,
    queryKey: listKey,
    queryFn: async ({ pageParam, signal }): Promise<IssuesPage> => {
      const page = await api.get(
        "/api/v2/issues",
        {},
        { limit: PAGE_SIZE, offset: pageParam, open: true, sort: "rank" },
        { signal }
      );
      if (page.total === null) throw new Error("The issue list did not report a total.");
      return { items: page.items ?? [], offset: page.offset, total: page.total };
    },
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  const { fetchNextPage } = issues;
  const loadMore = useCallback(() => fetchNextPage({ cancelRefetch: false }), [fetchNextPage]);
  const rows = useMemo(() => listedIssues(issues.data?.pages ?? []), [issues.data]);
  const total = issues.data?.pages.at(-1)?.total;

  return total === undefined ? (
    issues.isError ? (
      <QueryError
        error={issues.error}
        message="Could not load open issues."
        onRetry={() => void issues.refetch()}
        retrying={issues.isFetching}
      />
    ) : (
      <LoadingSkeleton label="Loading open issues" />
    )
  ) : (
    <IssuesAcrossTable
      hasMore={issues.hasNextPage}
      issues={rows}
      listKey={listKey}
      loadingMore={issues.isFetchingNextPage}
      moreError={issues.isFetchNextPageError ? issues.error : undefined}
      onLoadMore={loadMore}
      total={total}
    />
  );
}

export function IssuesAcrossPage(): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  const viewer = useQuery(whoAmIQuery()).data?.login;
  return (
    <section className="min-w-0">
      <header className="mb-3 flex min-h-12 items-center">
        <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>Issues</h1>
      </header>
      {viewer === undefined ? (
        <LoadingSkeleton label="Loading open issues" />
      ) : (
        <IssuesAcross key={viewer} viewer={viewer} />
      )}
    </section>
  );
}
