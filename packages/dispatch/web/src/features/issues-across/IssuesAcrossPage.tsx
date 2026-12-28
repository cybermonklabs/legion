import {
  DndContext,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useLayoutEffect, useMemo, useRef } from "react";

import { api } from "../../api/client";
import type { IssueSummary } from "../../api/types";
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
import { useRankMove } from "../rank-move/useRankMove";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { closestMatching, focusOnDocument, watchFocusLeaving } from "../shell/roving";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useIssuesAcrossPreview } from "./IssuesAcrossPreference";
import {
  countedPage,
  type IssuesPage,
  issuesAcrossKey,
  listIssues,
  listMoveCache,
} from "./list-move-cache";
import { RankedIssueRow } from "./RankedIssueRow";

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

function nextIssuesOffset(page: IssuesPage): number | undefined {
  const shown = (page.items ?? []).length;
  const next = page.offset + shown;
  return shown === 0 || next >= page.total ? undefined : next;
}

function IssuesAcrossTable({
  issues,
  hasMore,
  loadingMore,
  moreError,
  onLoadMore,
  total,
}: {
  issues: readonly IssueSummary[];
  hasMore: boolean;
  loadingMore: boolean;
  moreError: Error | undefined;
  onLoadMore: () => void;
  total: number;
}): ReactNode {
  useKeymapScope("project");
  const client = useQueryClient();
  const { move, error, pending } = useRankMove(listMoveCache(client));
  const pagingBusy = loadingMore || pending;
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
  const moveFocus = useRef<{ key: string; index: number; stopWatching: () => void } | null>(null);
  useLayoutEffect(() => () => moveFocus.current?.stopWatching(), []);
  const focusedRow = () => {
    const row = closestMatching(document.activeElement, `[${ISSUE_ROW_ATTRIBUTE}]`);
    return row !== null && layout.scrollRef.current?.contains(row) ? row : null;
  };
  const moveRow = ({ key, destination }: Parameters<typeof move>[0]) => {
    const index = issues.findIndex((issue) => issue.key === key);
    if (index < 0) return;
    const to = destination(issues, index);
    if (to < 0 || to >= issues.length || to === index) return;
    if (focusedRow()?.getAttribute(ISSUE_ROW_ATTRIBUTE) === key) {
      moveFocus.current?.stopWatching();
      const stopWatching = watchFocusLeaving(
        (into) =>
          into instanceof Element &&
          closestMatching(into, `[${ISSUE_ROW_ATTRIBUTE}]`)?.getAttribute(ISSUE_ROW_ATTRIBUTE) ===
            key,
        () => {
          moveFocus.current = null;
        }
      );
      moveFocus.current = { key, index, stopWatching };
    }
    move({ key, destination });
  };
  const moveFocused = (direction: 1 | -1) => {
    const key = focusedRow()?.getAttribute(ISSUE_ROW_ATTRIBUTE);
    if (key != null) moveRow({ key, destination: (_shown, from) => from + direction });
  };
  useKeymap(TABLE_NAMES.keymap.scope, [
    {
      effect: "moves the reader",
      id: "issues-move-down",
      keys: "Shift+J",
      label: "Move issue down",
      when: () => focusedRow() !== null,
      run: () => moveFocused(1),
    },
    {
      effect: "moves the reader",
      id: "issues-move-up",
      keys: "Shift+K",
      label: "Move issue up",
      when: () => focusedRow() !== null,
      run: () => moveFocused(-1),
    },
  ]);
  const { focusRow } = model;
  useLayoutEffect(() => {
    const waiting = moveFocus.current;
    if (waiting === null) return;
    const index = issues.findIndex(({ key }) => key === waiting.key);
    if (index >= 0 && index !== waiting.index) {
      waiting.index = index;
      if (focusOnDocument() || layout.scrollRef.current?.contains(document.activeElement)) {
        focusRow(waiting.key, undefined, "nearest");
      }
    }
    if (!pending) {
      waiting.stopWatching();
      moveFocus.current = null;
    }
  }, [focusRow, issues, layout.scrollRef, pending]);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
  const dragKeys = useMemo(() => issues.map(({ key }) => key), [issues]);
  const lastDrawn = model.virtualizer.getVirtualItems().at(-1)?.index;
  useEffect(() => {
    if (
      hasMore &&
      !pagingBusy &&
      moreError === undefined &&
      lastDrawn !== undefined &&
      lastDrawn >= rows.length - NEAR_END_ROWS
    ) {
      onLoadMore();
    }
  }, [hasMore, lastDrawn, pagingBusy, moreError, onLoadMore, rows.length]);

  return (
    <AllInContext.Provider value={issues.length === total}>
      <div className="mb-3" ref={layout.attachAbove}>
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {issues.length < total ? `Showing ${issues.length} of ` : ""}
          {total} {total === 1 ? "open issue" : "open issues"} in board order.
        </p>
      </div>
      {error === undefined ? null : (
        <p className={`mb-3 text-sm ${dangerText}`} role="alert">
          {error}
        </p>
      )}
      <DndContext
        collisionDetection={pointerWithin}
        onDragEnd={({ active, over }) => {
          if (over === null || active.id === over.id) return;
          moveRow({
            key: String(active.id),
            destination: (shown) => shown.findIndex(({ key }) => key === over.id),
          });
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
            renderGroup={() => null}
            renderRow={({ index, measure, row }) => (
              <RankedIssueRow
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
        <ShowMore fetching={pagingBusy} hasMore={hasMore} onFetch={onLoadMore} />
      ) : (
        <QueryError
          error={moreError}
          message="Could not load more issues."
          onRetry={onLoadMore}
          retrying={pagingBusy}
        />
      )}
    </AllInContext.Provider>
  );
}

function IssuesAcross(): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  const issues = useInfiniteQuery({
    getNextPageParam: nextIssuesOffset,
    initialPageParam: 0,
    queryKey: issuesAcrossKey,
    queryFn: async ({ pageParam }) =>
      countedPage(
        await api.get(
          "/api/v2/issues",
          {},
          { limit: PAGE_SIZE, offset: pageParam, open: true, sort: "rank" }
        )
      ),
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  const { fetchNextPage } = issues;
  const loadMore = useCallback(() => void fetchNextPage({ cancelRefetch: false }), [fetchNextPage]);
  const rows = useMemo(() => listIssues(issues.data?.pages ?? []), [issues.data]);
  const total = issues.data?.pages.at(-1)?.total;

  return (
    <section className="min-w-0">
      <header className="mb-3 flex min-h-12 items-center">
        <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>Issues</h1>
      </header>
      {issues.isError && total === undefined ? (
        <QueryError
          error={issues.error}
          message="Could not load open issues."
          onRetry={() => void issues.refetch()}
          retrying={issues.isFetching}
        />
      ) : total === undefined ? (
        <LoadingSkeleton label="Loading open issues" />
      ) : (
        <IssuesAcrossTable
          hasMore={issues.hasNextPage}
          issues={rows}
          loadingMore={issues.isFetchingNextPage}
          moreError={issues.isFetchNextPageError ? issues.error : undefined}
          onLoadMore={loadMore}
          total={total}
        />
      )}
    </section>
  );
}

export function IssuesAcrossPage(): ReactNode {
  const [shown] = useIssuesAcrossPreview();
  return shown ? <IssuesAcross /> : <NotFoundPage />;
}
