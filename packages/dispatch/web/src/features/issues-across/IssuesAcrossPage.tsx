import {
  DndContext,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, verticalListSortingStrategy } from "@dnd-kit/sortable";
import {
  type FetchStatus,
  hashKey,
  type InfiniteData,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type CellContext, flexRender } from "@tanstack/react-table";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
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
import { IssueRow } from "../../components/list/IssueRow";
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
  type Item,
} from "../project/issues-table-model";
import { GroupRow } from "../project/issues-table-rows";
import { useRankMove } from "../rank-move/useRankMove";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { closestMatching, focusOnDocument, watchFocusLeaving } from "../shell/roving";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { InheritedRank } from "./InheritedRank";
import { IssuesAcrossControls } from "./IssuesAcrossControls";
import { useIssuesAcrossPreview } from "./IssuesAcrossPreference";
import {
  acrossParams,
  type IssuesAcrossParams,
  useIssuesAcrossAddress,
} from "./issues-across-address";
import { type IssueRanks, useIssuesAcrossRank } from "./issues-across-rank";
import {
  type IssuesPage,
  type ListKey,
  type ListPosition,
  listIssues,
  listMoveCache,
} from "./list-move-cache";
import {
  INITIAL_PAGING,
  type ListQueryStatus,
  type ListSnapshot,
  type PagingEvent,
  type PagingState,
  pagingStepNow,
} from "./paging-decision";
import { RankedIssueRow } from "./RankedIssueRow";
import { useIssuePageRefresh } from "./useIssuePageRefresh";

const PAGE_SIZE = 100;
const NEAR_END_ROWS = 20;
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
const RankContext = createContext<IssueRanks | undefined>(undefined);
const ignoreTableChange = () => {};

function nextIssuesOffset(page: IssuesPage): number | undefined {
  if (page.next_cursor === null) return undefined;
  const shown = (page.items ?? []).length;
  const next = page.offset + shown;
  return shown === 0 || page.total === null || next >= page.total ? undefined : next;
}

function nextPosition(page: IssuesPage): ListPosition | undefined {
  const offset = nextIssuesOffset(page);
  if (offset === undefined || page.next_cursor === undefined || page.next_cursor === null) {
    return offset;
  }
  return { offset, cursor: page.next_cursor };
}

function IssueRankMark({ issueKey }: { issueKey: string }): ReactNode {
  const rank = useContext(RankContext);
  return <InheritedRank entry={rank?.entries.get(issueKey)} loans={rank?.loans.get(issueKey)} />;
}

function IssuesAcrossTable({
  group,
  sort,
  listKey,
  openOnly,
  issues,
  nextOffset,
  listNow,
  onListChange,
  listStatus,
  loadingMore,
  moreError,
  onLoadMore,
  total,
}: {
  group: IssuesAcrossParams["group"];
  sort: IssuesAcrossParams["sort"];
  listKey: ListKey;
  openOnly: boolean;
  issues: readonly IssueSummary[];
  nextOffset: number | undefined;
  listNow: () => { status: ListQueryStatus; nextOffset: number | undefined; loaded: number };
  onListChange: (listener: () => void) => () => void;
  listStatus: FetchStatus;
  loadingMore: boolean;
  moreError: Error | undefined;
  onLoadMore: () => Promise<{ error: Error | null; isFetchNextPageError: boolean }>;
  total: number;
}): ReactNode {
  useKeymapScope("project");
  const movable = group === undefined && (sort === undefined || sort === "rank");
  const Row = movable ? RankedIssueRow : IssueRow;
  const client = useQueryClient();
  const { move, error, pending } = useRankMove(listMoveCache(client, listKey));
  const layout = useTableLayout("dispatch-issues-across", COLUMN_LAYOUT);
  const firstIssueKey = issues[0]?.key;
  const titleElementTiming = useCallback(
    (key: string) => (key === firstIssueKey ? "issues-list-first-row" : undefined),
    [firstIssueKey]
  );
  const allColumns = useIssueTableColumns(
    undefined,
    layout.responsive.compact,
    ignoreTableChange,
    COLUMN_LAYOUT,
    { titleElementTiming }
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
                <IssueRankMark issueKey={cell.row.id} />
              </>
            ),
          }),
          enableColumnFilter: false,
          enableGrouping: column.id === group,
          enableSorting: false,
        })),
    [allColumns, group]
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
    state: group === undefined ? TABLE_STATE : { ...TABLE_STATE, grouping: [group] },
    viewKey: listKey[2],
  });
  const moveFocus = useRef<{ key: string; index: number; stopWatching: () => void } | null>(null);
  useLayoutEffect(() => () => moveFocus.current?.stopWatching(), []);
  const focusedRow = () => {
    const row = closestMatching(document.activeElement, `[${ISSUE_ROW_ATTRIBUTE}]`);
    return row !== null && layout.scrollRef.current?.contains(row) ? row : null;
  };
  const moveRow = ({ key, destination }: Parameters<typeof move>[0]) => {
    if (!movable) return;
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
  const { virtualizer } = model;
  const lastDrawn = virtualizer.getVirtualItems().at(-1)?.index;
  const paging = useRef<PagingState>(INITIAL_PAGING);
  const failedError = useRef<Error | null>(null);
  const [retryShown, setRetryShown] = useState(false);
  const snapshot = useCallback((): ListSnapshot => {
    const list = listNow();
    const drawn = virtualizer.getVirtualItems().at(-1)?.index;
    return {
      endDrawn: drawn !== undefined && drawn >= list.loaded - NEAR_END_ROWS,
      nextOffset: list.nextOffset,
      status: pending ? "paused" : list.status,
    };
  }, [listNow, pending, virtualizer]);
  const dispatch = useCallback(
    (event?: PagingEvent) => {
      const step = pagingStepNow(paging.current, snapshot(), event);
      paging.current = step.state;
      const offset = step.request;
      if (offset !== undefined) {
        void onLoadMore().then((result) => {
          if (result.isFetchNextPageError) failedError.current = result.error;
          dispatch({ type: "settled", offset, ok: !result.isFetchNextPageError });
        });
      }
      const { failed, nextOffset: next } = paging.current;
      setRetryShown(next !== undefined && failed.includes(next));
    },
    [onLoadMore, snapshot]
  );
  useEffect(() => dispatch(), [dispatch, lastDrawn, listStatus, nextOffset, rows.length]);
  useEffect(() => onListChange(() => dispatch()), [dispatch, onListChange]);

  const issueNoun = openOnly ? "open issue" : "issue";

  return (
    <AllInContext.Provider value={issues.length === total}>
      <div className="mb-3" ref={layout.attachAbove}>
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {issues.length < total ? `Showing ${issues.length} of ` : ""}
          {total} {issueNoun}
          {total === 1 ? "" : "s"}{" "}
          {sort === "priority"
            ? "by priority"
            : sort === "created"
              ? "by creation time"
              : sort === "updated"
                ? "by last update"
                : "in board order"}
          .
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
            empty={openOnly ? "No open issues." : "No matching issues."}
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
      {retryShown ? (
        <QueryError
          error={moreError ?? failedError.current ?? new Error("Could not load more issues.")}
          message="Could not load more issues."
          onRetry={() => dispatch({ type: "retry" })}
          retrying={loadingMore}
        />
      ) : (
        <ShowMore
          fetching={loadingMore}
          hasMore={nextOffset !== undefined}
          onFetch={() => dispatch({ type: "show more" })}
        />
      )}
    </AllInContext.Provider>
  );
}

function IssuesAcross({ viewer }: { viewer: string }): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  const [address, changeAddress] = useIssuesAcrossAddress();
  const params = useMemo(() => acrossParams(address), [address]);
  const openOnly = params.open === true;
  const listKey = useMemo<ListKey>(() => {
    if (openOnly && params.sort === "rank" && Object.keys(params).length === 2) {
      return ["issues-across", viewer, "open-rank"];
    }
    return ["issues-across", viewer, JSON.stringify(params), params.pinned ? "pinned" : "filtered"];
  }, [openOnly, params, viewer]);
  const client = useQueryClient();
  useEffect(
    () => () => {
      client.removeQueries({ queryKey: listKey, exact: true });
      client.removeQueries({ queryKey: ["issues-across-rank", viewer], type: "inactive" });
    },
    [client, listKey, viewer]
  );
  const issues = useInfiniteQuery<
    IssuesPage,
    Error,
    InfiniteData<IssuesPage, ListPosition>,
    ListKey,
    ListPosition
  >({
    getNextPageParam: nextPosition,
    initialPageParam: 0 as ListPosition,
    queryKey: listKey,
    queryFn: async ({ pageParam }) => {
      const position =
        typeof pageParam === "number" ? { offset: pageParam } : { cursor: pageParam.cursor };
      const page = await api.get(
        "/api/v2/issues",
        {},
        { limit: PAGE_SIZE, ...position, ...params }
      );
      // The paging reducer tracks local row positions; a keyset response has no server offset.
      return typeof pageParam === "number" ? page : { ...page, offset: pageParam.offset };
    },
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  useIssuePageRefresh(client, listKey, issues.data);
  const rank = useIssuesAcrossRank(viewer, issues.data?.pages ?? []);
  const { fetchNextPage } = issues;
  const loadMore = useCallback(() => fetchNextPage({ cancelRefetch: false }), [fetchNextPage]);
  const listNow = useCallback(() => {
    const pages = client.getQueryData<InfiniteData<IssuesPage, ListPosition>>(listKey)?.pages ?? [];
    const last = pages.at(-1);
    const keys = new Set<string>();
    for (const page of pages) {
      for (const issue of page.items ?? []) keys.add(issue.key);
    }
    return {
      loaded: keys.size,
      nextOffset: last === undefined ? undefined : nextIssuesOffset(last),
      status: client.getQueryState(listKey)?.fetchStatus ?? "idle",
    };
  }, [client, listKey]);
  const onListChange = useCallback(
    (listener: () => void) => {
      const hash = hashKey(listKey);
      return client.getQueryCache().subscribe((event) => {
        if (event.query.queryHash === hash) listener();
      });
    },
    [client, listKey]
  );
  const rows = useMemo(() => listIssues(issues.data?.pages ?? []), [issues.data]);
  const lastPage = issues.data?.pages.at(-1);
  const total = lastPage?.total ?? undefined;

  return (
    <section className="min-w-0">
      <header className="mb-3 flex min-h-12 items-center">
        <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>Issues</h1>
      </header>
      <IssuesAcrossControls address={address} change={changeAddress} />
      {issues.isError && total === undefined ? (
        <QueryError
          error={issues.error}
          message={openOnly ? "Could not load open issues." : "Could not load issues."}
          onRetry={() => void issues.refetch()}
          retrying={issues.isFetching}
        />
      ) : total === undefined ? (
        <LoadingSkeleton label={openOnly ? "Loading open issues" : "Loading issues"} />
      ) : (
        <RankContext.Provider value={rank}>
          <IssuesAcrossTable
            key={listKey[2]}
            listKey={listKey}
            group={address.group}
            sort={address.sort}
            openOnly={openOnly}
            issues={rows}
            listNow={listNow}
            onListChange={onListChange}
            listStatus={issues.fetchStatus}
            loadingMore={issues.isFetchingNextPage}
            nextOffset={lastPage === undefined ? undefined : nextIssuesOffset(lastPage)}
            moreError={issues.isFetchNextPageError ? issues.error : undefined}
            onLoadMore={loadMore}
            total={issues.hasNextPage ? total : rows.length}
          />
        </RankContext.Provider>
      )}
    </section>
  );
}

export function IssuesAcrossPage(): ReactNode {
  const [shown] = useIssuesAcrossPreview();
  const viewer = useQuery(whoAmIQuery()).data?.login;
  if (!shown) return <NotFoundPage />;
  if (viewer === undefined) return <LoadingSkeleton label="Loading open issues" />;
  return <IssuesAcross key={viewer} viewer={viewer} />;
}
