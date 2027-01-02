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
import { IconButton } from "@legion/design/ui";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { ApiError, api, isUnauthorized } from "../../api/client";
import { userStateQuery, whoAmIQuery } from "../../api/queries";
import { backgroundRead, readingAs, sameRead } from "../../api/read-purpose";
import { DataTable, type DataTableState, useDataTable } from "../../components/DataTable";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { ShowMore } from "../../components/ShowMore";
import { focusedTableRow } from "../../components/table-keys";
import { useTableLayout } from "../../components/table-layout";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import { useNextPageFocus } from "../../hooks/useNextPageFocus";
import { dangerText, textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import {
  AllInContext,
  issueTableLayout,
  useIssueTableColumns,
} from "../project/issues-table-columns";
import {
  ALL_ROWS,
  buildItems,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_ROW_ATTRIBUTE,
  ISSUE_TABLE_NAMES,
  ISSUE_TABLE_NOUN,
} from "../project/issues-table-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import {
  type IssuesAcrossPage as IssuesPage,
  issuesAcrossList,
  listedIssues,
  type NeighbourRank,
} from "./issues-across-model";
import { RankedIssueRow } from "./RankedIssueRow";
import { lostListAccess, useListMoves } from "./useListMoves";

const PAGE_SIZE = 100;
const NEAR_END_ROWS = 20;
const COLUMNS = ["status", "key", "title", "project", "labels", "claim", "created"] as const;
const COLUMN_LAYOUT = issueTableLayout(["project"], COLUMNS, {}, 0, ["key"]);
const TABLE_NAMES = {
  ...ISSUE_TABLE_NAMES,
  keymap: { ...ISSUE_TABLE_NAMES.keymap, scope: "issues" as const, select: undefined },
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

const PAGING_REFUSALS: Readonly<Record<string, true>> = {
  PAGE_TOKEN_EXPIRED: true,
  PAGE_TOKEN_FILTERS: true,
  PAGE_TOKEN_INVALID: true,
};

function dragRank(
  keys: readonly string[],
  active: string,
  over: string
): NeighbourRank | undefined {
  const from = keys.indexOf(active);
  const to = keys.indexOf(over);
  if (from === -1 || to === -1 || from === to) return undefined;
  return to < from ? { before: over } : { after: over };
}

type LoadMore = () => Promise<readonly IssueSummary[] | undefined>;

function IssuesAcrossTable({
  hasMore,
  issues,
  move,
  loadingMore,
  refreshing,
  moreError,
  onLoadMore,
  pending,
  total,
}: {
  hasMore: boolean;
  issues: readonly IssueSummary[];
  move: (key: string, rank: NeighbourRank) => boolean;
  loadingMore: boolean;
  refreshing: boolean;
  moreError: Error | undefined;
  onLoadMore: LoadMore;
  pending: boolean;
  total: number;
}): ReactNode {
  useKeymapScope(TABLE_NAMES.keymap.scope);
  const layout = useTableLayout("dispatch-issues-across", COLUMN_LAYOUT);
  const userState = useQuery(userStateQuery());
  const allColumns = useIssueTableColumns(
    userState.data,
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
  const followed = useRef<{
    key: string;
    origin: Element;
    previous: readonly IssueSummary[];
  } | null>(null);
  const mounted = useRef(false);
  useLayoutEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const focusedKey = () =>
    focusedTableRow(layout.scrollRef.current, ISSUE_ROW_ATTRIBUTE)?.getAttribute(
      ISSUE_ROW_ATTRIBUTE
    );
  const moveRow = async (key: string, step: 1 | -1) => {
    const origin = document.activeElement;
    const from = issues.findIndex((issue) => issue.key === key);
    if (from < 0) return;
    let neighbour: IssueSummary | undefined = issues[from + step];
    if (neighbour === undefined && step === 1 && hasMore) {
      const loaded = await onLoadMore();
      const index = loaded?.findIndex((issue) => issue.key === key) ?? -1;
      if (index >= 0) neighbour = loaded?.[index + 1];
    }
    if (neighbour === undefined || !mounted.current) return;
    if (move(key, step < 0 ? { before: neighbour.key } : { after: neighbour.key })) {
      if (origin !== null && document.activeElement === origin) {
        followed.current = { key, origin, previous: issues };
      }
    }
  };
  useKeymap(TABLE_NAMES.keymap.scope, [
    {
      effect: "moves the reader",
      id: "issues-move-down",
      keys: "Shift+J",
      label: "Move issue down",
      when: () => focusedKey() != null,
      run: () => {
        const key = focusedKey();
        if (key != null) void moveRow(key, 1);
      },
    },
    {
      effect: "moves the reader",
      id: "issues-move-up",
      keys: "Shift+K",
      label: "Move issue up",
      when: () => focusedKey() != null,
      run: () => {
        const key = focusedKey();
        if (key != null) void moveRow(key, -1);
      },
    },
  ]);
  const { focusRow } = model;
  useLayoutEffect(() => {
    const focus = followed.current;
    if (focus === null || issues === focus.previous) return;
    followed.current = null;
    if (document.activeElement === focus.origin || document.activeElement === document.body) {
      const step = focus.origin.getAttribute("data-rank-step");
      const selector = focus.origin.matches(`[${ISSUE_LINK_ATTRIBUTE}]`)
        ? `[${ISSUE_LINK_ATTRIBUTE}]`
        : step === null
          ? undefined
          : `[data-rank-step="${CSS.escape(step)}"]`;
      focusRow(focus.key, selector, "nearest");
    }
  }, [focusRow, issues]);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
  const dragKeys = useMemo(() => issues.map(({ key }) => key), [issues]);
  const accessibility: ComponentProps<typeof DndContext>["accessibility"] = {
    screenReaderInstructions: {
      draggable: "Focus an issue row and press Shift+J to move it down or Shift+K to move it up.",
    },
    announcements: {
      onDragStart: ({ active }) => `Picked up ${active.id}.`,
      onDragOver: ({ over }) => (over === null ? undefined : `Over ${over.id}.`),
      onDragEnd: ({ active, over }) => {
        const rank =
          over === null ? undefined : dragRank(dragKeys, String(active.id), String(over.id));
        if (rank === undefined) return `${active.id} was not moved.`;
        return rank.before === undefined
          ? `Moving ${active.id} after ${rank.after}.`
          : `Moving ${active.id} before ${rank.before}.`;
      },
      onDragCancel: ({ active }) => `Cancelled the move of ${active.id}.`,
    },
  };
  const lastDrawn = model.virtualizer.getVirtualItems().at(-1)?.index;
  const pagingBusy = refreshing || pending;
  useEffect(() => {
    if (
      hasMore &&
      !pagingBusy &&
      moreError === undefined &&
      lastDrawn !== undefined &&
      lastDrawn >= rows.length - NEAR_END_ROWS
    ) {
      void readingAs(backgroundRead(), onLoadMore);
    }
  }, [hasMore, lastDrawn, moreError, onLoadMore, pagingBusy, rows.length]);
  const allIn = issues.length === total;
  const { onPagePress, pageControlRef, section } = useNextPageFocus({
    hasMore,
    last: issues.at(-1)?.key,
    rowAttribute: ISSUE_ROW_ATTRIBUTE,
    stopIn: (row) => (row instanceof HTMLElement ? row : undefined),
  });
  const pagePress = useRef<{ control: HTMLButtonElement; last: string | undefined } | undefined>(
    undefined
  );
  useLayoutEffect(() => {
    if (hasMore || pagePress.current === undefined) return;
    const { control, last } = pagePress.current;
    pagePress.current = undefined;
    const active = document.activeElement;
    if (active !== control && active !== section.current && active !== document.body) return;
    const at = issues.findIndex(({ key }) => key === last);
    const firstNew: IssueSummary | undefined = issues[at + 1];
    if (at >= 0 && firstNew !== undefined) focusRow(firstNew.key, undefined, "nearest");
  }, [focusRow, hasMore, issues, section]);

  return (
    <AllInContext.Provider value={allIn}>
      <section aria-label="Ranked issues" ref={section} tabIndex={-1}>
        <div className="mb-3" ref={layout.attachAbove}>
          <p className={`text-sm ${textSecondaryOnCanvas}`}>
            {allIn ? "" : `Showing ${issues.length} of `}
            {total} {total === 1 ? "open issue" : "open issues"} in board order, across every
            project you can see. Legion reads this order to choose which issue to start and merge
            next. To move an issue, drag its row or press its up or down arrow. On a phone, press
            and hold the row before dragging. With a row focused, press Shift+J to move it down or
            Shift+K to move it up.
          </p>
        </div>
        <DndContext
          accessibility={accessibility}
          collisionDetection={pointerWithin}
          onDragEnd={({ active, over }) => {
            if (over === null) return;
            const key = String(active.id);
            const rank = dragRank(dragKeys, key, String(over.id));
            if (rank !== undefined) move(key, rank);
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
              noun={ISSUE_TABLE_NOUN}
              onOpenFilterChange={ignoreTableChange}
              openFilter={undefined}
              scrollTestId="issues-across-scroll"
              trailingWidth={112}
            >
              {({ index, measure, row }) => {
                if (row === undefined) return null;
                const key = row.original.issue.key;
                return (
                  <RankedIssueRow
                    actions={
                      <span className="inline-flex gap-1">
                        <IconButton
                          aria-disabled={index === 0 || undefined}
                          data-rank-step="up"
                          icon="chevron-up"
                          label={`Move ${key} up`}
                          onClick={() => void moveRow(key, -1)}
                          variant="secondary-small"
                        />
                        <IconButton
                          aria-disabled={(!hasMore && index === rows.length - 1) || undefined}
                          data-rank-step="down"
                          icon="chevron-down"
                          label={`Move ${key} down`}
                          onClick={() => void moveRow(key, 1)}
                          variant="secondary-small"
                        />
                      </span>
                    }
                    allIn={allIn}
                    busy={false}
                    index={index}
                    measure={measure}
                    moved={NO_MOVES}
                    onStartNext={undefined}
                    row={row}
                  />
                );
              }}
            </DataTable>
          </SortableContext>
        </DndContext>
        {moreError === undefined ? (
          <ShowMore
            controlRef={pageControlRef}
            fetching={loadingMore}
            hasMore={hasMore}
            onFetch={onLoadMore}
            onPagePress={(control) => {
              pagePress.current = { control, last: issues.at(-1)?.key };
              onPagePress(control);
            }}
          />
        ) : (
          <QueryError
            error={moreError}
            message="Could not load more issues."
            onRetry={onLoadMore}
            retrying={loadingMore}
          />
        )}
      </section>
    </AllInContext.Provider>
  );
}

function IssuesAcross({ viewer }: { viewer: string }): ReactNode {
  const list = useMemo(() => issuesAcrossList(viewer), [viewer]);
  const listKey = list.queryKey;
  const { error: moveError, isViewer, move, pending, waitForMoves } = useListMoves(listKey, viewer);
  const client = useQueryClient();
  useEffect(
    () => () => client.removeQueries({ exact: true, queryKey: listKey }),
    [client, listKey]
  );
  const issues = useInfiniteQuery({
    ...list,
    queryFn: async ({ pageParam, signal }): Promise<IssuesPage> => {
      const read = sameRead();
      const moving = waitForMoves();
      if (moving !== undefined) await moving;
      signal.throwIfAborted();
      const page = await read(() =>
        api.get(
          "/api/v2/issues",
          {},
          {
            limit: PAGE_SIZE,
            open: true,
            sort: "rank",
            ...(pageParam === undefined ? { continuation: true } : { page_token: pageParam }),
          },
          { signal }
        )
      );
      if (page.total === null) throw new Error("The issue list did not report a total.");
      const items = page.items ?? [];
      const next =
        page.next == null
          ? undefined
          : (new URL(page.next, window.location.origin).searchParams.get("page_token") ??
            undefined);
      if (
        (page.next != null && (next === undefined || next === pageParam || items.length === 0)) ||
        (pageParam === undefined && next === undefined && page.total !== items.length)
      ) {
        throw new Error("The issue list did not supply a valid next page.");
      }
      return { items, next, total: page.total };
    },
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  const { fetchNextPage, refetch } = issues;
  const loadMore = useCallback<LoadMore>(async () => {
    const read = sameRead();
    const moving = waitForMoves();
    if (moving !== undefined) await moving;
    const state = client.getQueryState(listKey);
    if (!isViewer() || state?.data === undefined) return undefined;
    const nextPage = () => read(() => fetchNextPage({ cancelRefetch: false }));
    let result = await nextPage();
    if (!isViewer() || result.isError) return undefined;
    if (
      state.fetchStatus !== "idle" &&
      result.hasNextPage &&
      (result.data?.pages.length ?? 0) <= state.data.pages.length
    ) {
      result = await nextPage();
    }
    return isViewer() && !result.isError ? listedIssues(result.data?.pages ?? []) : undefined;
  }, [client, fetchNextPage, isViewer, listKey, waitForMoves]);
  const rows = useMemo(() => listedIssues(issues.data?.pages ?? []), [issues.data]);
  const tokenRefused =
    issues.error instanceof ApiError && Object.hasOwn(PAGING_REFUSALS, issues.error.code ?? "");
  const accessLost = lostListAccess(issues.error);
  const restarted = useRef(false);
  const restart = useCallback(
    () => client.resetQueries({ exact: true, queryKey: listKey }),
    [client, listKey]
  );
  useEffect(() => {
    if (tokenRefused && !restarted.current) {
      restarted.current = true;
      void readingAs(backgroundRead(), restart);
    } else if (issues.isSuccess && (issues.data.pages.length > 1 || !issues.hasNextPage)) {
      restarted.current = false;
    }
  }, [issues.data, issues.hasNextPage, issues.isSuccess, restart, tokenRefused]);
  useLayoutEffect(() => {
    if (accessLost || tokenRefused) {
      client
        .getQueryCache()
        .find({ exact: true, queryKey: listKey })
        ?.setState({ data: undefined });
    }
  }, [accessLost, client, listKey, tokenRefused]);
  const total = issues.data?.pages[0]?.total;
  const wrongTotal =
    total !== undefined &&
    ((issues.hasNextPage ? rows.length >= total : rows.length !== total) ||
      issues.data?.pages.some((page) => page.total !== total) === true);
  const moreError = issues.isFetchNextPageError ? issues.error : undefined;
  const refetchError = issues.isRefetchError ? issues.error : undefined;

  return (
    <>
      {moveError === undefined ? null : (
        <p className={`mb-2 text-sm ${dangerText}`} role="alert">
          {moveError}
        </p>
      )}
      {accessLost || tokenRefused || wrongTotal || (total === undefined && issues.isError) ? (
        <QueryError
          error={tokenRefused ? undefined : issues.error}
          message="Could not load open issues."
          onRetry={tokenRefused || wrongTotal ? restart : () => void refetch()}
          retrying={issues.isFetching}
        />
      ) : total === undefined ? (
        <LoadingSkeleton label="Loading open issues" />
      ) : (
        <>
          {refetchError === undefined ? null : (
            <QueryError
              error={refetchError}
              message="Could not load open issues."
              onRetry={() => refetch()}
              retrying={issues.isFetching}
            />
          )}
          <IssuesAcrossTable
            hasMore={issues.hasNextPage}
            issues={rows}
            loadingMore={issues.isFetchingNextPage}
            refreshing={issues.isFetching || refetchError !== undefined}
            moreError={moreError}
            move={move}
            onLoadMore={loadMore}
            pending={pending}
            total={total}
          />
        </>
      )}
    </>
  );
}

export function IssuesAcrossPage(): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  const identity = useQuery(whoAmIQuery());
  const viewer = isUnauthorized(identity.error) ? undefined : identity.data?.login;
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
