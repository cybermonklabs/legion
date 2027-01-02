import {
  type CollisionDetection,
  DndContext,
  DragOverlay,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, verticalListSortingStrategy } from "@dnd-kit/sortable";
import type { IssueSummary } from "@legion/contracts";
import { IconButton } from "@legion/design/ui";
import { focusManager, useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from "react";
import { pageShown } from "../../api/background-budget";
import { ApiError, api, isReadRefusal, isUnauthorized } from "../../api/client";
import type { Result } from "../../api/paths";
import { userStateQuery, whoAmIQuery } from "../../api/queries";
import { queryRetry } from "../../api/query-client";
import { backgroundRead, readingAs, sameRead } from "../../api/read-purpose";
import { DataTable, type DataTableState, useDataTable } from "../../components/DataTable";
import { focusLost, useFocusLossOwner } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { useDelayedFocus } from "../../components/reader-acts";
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
  type IssuesAcrossData,
  type IssuesAcrossPage as IssuesPage,
  issuesAcrossList,
  listedIssues,
  type NeighbourRank,
} from "./issues-across-model";
import { RankedIssueRow } from "./RankedIssueRow";
import { useRankedRowRefreshes } from "./ranked-row-refresh";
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
const NO_KEYS: ReadonlySet<string> = new Set();
const ignoreTableChange = () => {};
const MOVE_BINDINGS = [
  { id: "issues-move-down", keys: "Shift+J", label: "Move issue down", step: 1 },
  { id: "issues-move-up", keys: "Shift+K", label: "Move issue up", step: -1 },
] as const;

const PAGING_REFUSALS: Readonly<Record<string, true>> = {
  PAGE_TOKEN_CALLER: true,
  PAGE_TOKEN_EXPIRED: true,
  PAGE_TOKEN_FILTERS: true,
  PAGE_TOKEN_INVALID: true,
};

class InvalidContinuation extends Error {}

function continuationRefused(cause: unknown): boolean {
  return (
    cause instanceof InvalidContinuation ||
    (cause instanceof ApiError && Object.hasOwn(PAGING_REFUSALS, cause.code ?? ""))
  );
}

function rankPast(keys: readonly string[], from: number, to: number): NeighbourRank | undefined {
  const neighbour = keys[to];
  if (from < 0 || neighbour === undefined || from === to) return undefined;
  if (to < from) {
    const after = keys[to - 1];
    return after === undefined ? { before: neighbour } : { before: neighbour, after };
  }
  const before = keys[to + 1];
  return before === undefined ? { after: neighbour } : { after: neighbour, before };
}

function issuesPageOf(
  answer: Result<"/api/v2/issues", "get">,
  pageParam: string | undefined
): IssuesPage {
  if (answer.total === null) throw new Error("The issue list did not report a total.");
  const items = answer.items ?? [];
  const next =
    answer.next != null && URL.canParse(answer.next, window.location.origin)
      ? (new URL(answer.next, window.location.origin).searchParams.get("page_token") ?? undefined)
      : undefined;
  if (answer.next != null && (!next || next === pageParam || items.length === 0)) {
    throw new InvalidContinuation("The issue list did not supply a valid next page.");
  }
  if (pageParam === undefined && next === undefined && answer.total !== items.length) {
    throw new Error("The issue list did not supply a valid next page.");
  }
  return { items, next, total: answer.total };
}

type LoadMore = (pressedOn?: string) => Promise<void>;

interface PageRecoveryFocus {
  readonly key: string;
  readonly from: IssuesAcrossData;
  readonly landing: AbortController;
}

function IssuesAcrossTable({
  hasMore,
  issues,
  move,
  loadingMore,
  refreshing,
  moreError,
  onLoadMore,
  fallbackFocus,
  keepPlace,
  recoveryFocus,
  pageCount,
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
  fallbackFocus: RefObject<HTMLHeadingElement | null>;
  keepPlace: () => void;
  recoveryFocus: PageRecoveryFocus | undefined;
  pageCount: number;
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
    { holdClaimReads: true }
  );
  const columns = useMemo(
    () =>
      allColumns
        .filter(({ id }) => id !== undefined && SHOWN_COLUMNS.has(id))
        .map((column) => ({
          ...column,
          enableColumnFilter: false,
          enableGrouping: false,
          enableResizing: false,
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
  const focusedKey = () =>
    focusedTableRow(layout.scrollRef.current, ISSUE_ROW_ATTRIBUTE)?.getAttribute(
      ISSUE_ROW_ATTRIBUTE
    );
  const issueKeys = useMemo(() => issues.map(({ key }) => key), [issues]);
  const moveRow = (key: string, step: 1 | -1) => {
    const origin = document.activeElement;
    const from = issueKeys.indexOf(key);
    if (from < 0) return;
    const rank = rankPast(issueKeys, from, from + step);
    if (step === 1 && hasMore && rank?.before === undefined) {
      void onLoadMore(key);
      return;
    }
    if (rank !== undefined && move(key, rank)) {
      keepPlace();
      if (origin !== null && document.activeElement === origin) {
        followed.current = { key, origin, previous: issues };
      }
    }
  };
  useKeymap(
    TABLE_NAMES.keymap.scope,
    MOVE_BINDINGS.map(({ step, ...binding }) => ({
      ...binding,
      effect: "moves the reader",
      when: () => focusedKey() != null,
      run: () => {
        const key = focusedKey();
        if (key != null) void moveRow(key, step);
      },
    }))
  );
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
  const [draggedKey, setDraggedKey] = useState<string>();
  const dragged = issues.find(({ key }) => key === draggedKey);
  const collisionFrame = useRef<Parameters<CollisionDetection>[0] | undefined>(undefined);
  const releasedRank = useRef<NeighbourRank | undefined>(undefined);
  const { scrollRef } = layout;
  const collide = useCallback<CollisionDetection>(
    (args) => {
      const box = scrollRef.current;
      const point = args.pointerCoordinates;
      if (box === null || point === null) return [];
      const bounds = box.getBoundingClientRect();
      const heading = box.querySelector("thead th");
      const top = Math.max(bounds.top, heading?.getBoundingClientRect().bottom ?? bounds.top);
      if (
        point.y < top ||
        point.y >= bounds.bottom ||
        point.x < bounds.left ||
        point.x >= bounds.right
      ) {
        return [];
      }
      return pointerWithin(args);
    },
    [scrollRef]
  );
  useLayoutEffect(() => {
    const released = (event: MouseEvent | TouchEvent) => {
      const frame = collisionFrame.current;
      const point = "changedTouches" in event ? event.changedTouches[0] : event;
      if (frame === undefined || point === undefined) return;
      const [hit] = collide({
        ...frame,
        pointerCoordinates: { x: point.clientX, y: point.clientY },
      });
      releasedRank.current =
        hit === undefined
          ? undefined
          : rankPast(
              issueKeys,
              issueKeys.indexOf(String(frame.active.id)),
              issueKeys.indexOf(String(hit.id))
            );
    };
    document.addEventListener("mouseup", released, true);
    document.addEventListener("touchend", released, true);
    return () => {
      document.removeEventListener("mouseup", released, true);
      document.removeEventListener("touchend", released, true);
    };
  }, [collide, issueKeys]);
  const accessibility: ComponentProps<typeof DndContext>["accessibility"] = {
    screenReaderInstructions: {
      draggable: "Focus an issue row and press Shift+J to move it down or Shift+K to move it up.",
    },
    announcements: {
      onDragStart: ({ active }) => `Picked up ${active.id}.`,
      onDragOver: ({ over }) =>
        over === null ? "No issue at the drop point." : `Over ${over.id}.`,
      onDragEnd: ({ active }) => {
        const rank = releasedRank.current;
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
  const recoveryPending = recoveryFocus !== undefined && !recoveryFocus.landing.signal.aborted;
  const canSeekFocus = recoveryPending && recoveryFocus.from.pages.length > pageCount;
  useEffect(() => {
    if (
      hasMore &&
      !pagingBusy &&
      moreError === undefined &&
      (canSeekFocus || (lastDrawn !== undefined && lastDrawn >= rows.length - NEAR_END_ROWS))
    ) {
      void readingAs(backgroundRead(), onLoadMore);
    }
  }, [canSeekFocus, hasMore, lastDrawn, moreError, onLoadMore, pagingBusy, rows.length]);
  const allIn = issues.length === total;
  const { onPagePress, pageControlRef, section } = useNextPageFocus({
    hasMore,
    last: issues.at(-1)?.key,
    rowAttribute: ISSUE_ROW_ATTRIBUTE,
    stopIn: (row) => (row instanceof HTMLElement ? row : undefined),
  });
  const focusingRecovery = useRef<AbortSignal | undefined>(undefined);
  useLayoutEffect(() => {
    if (recoveryFocus === undefined || recoveryFocus.landing.signal.aborted) return;
    if (issues.some(({ key }) => key === recoveryFocus.key)) {
      const { landing } = recoveryFocus;
      if (focusingRecovery.current === landing.signal) return;
      focusingRecovery.current = landing.signal;
      const cancel = focusRow(recoveryFocus.key, undefined, "nearest", () => landing.abort());
      if (!landing.signal.aborted) {
        landing.signal.addEventListener("abort", cancel, { once: true });
      }
    } else if (!hasMore || !canSeekFocus || moreError !== undefined) {
      recoveryFocus.landing.abort();
      fallbackFocus.current?.focus({ preventScroll: true });
    }
  }, [canSeekFocus, fallbackFocus, focusRow, hasMore, issues, moreError, recoveryFocus]);
  const watchPagePress = useDelayedFocus();
  const pagePress = useRef<
    | {
        control: HTMLButtonElement;
        last: string | undefined;
        landing: AbortController;
      }
    | undefined
  >(undefined);
  useLayoutEffect(() => {
    if (hasMore || pagePress.current === undefined) return;
    const { control, last, landing } = pagePress.current;
    pagePress.current = undefined;
    const relevant = !landing.signal.aborted;
    landing.abort();
    if (!relevant) return;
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
            Legion reads this order to choose which issue to start and merge next.
          </p>
        </div>
        <DndContext
          accessibility={accessibility}
          collisionDetection={(args) => {
            collisionFrame.current = args;
            return collide(args);
          }}
          onDragCancel={() => {
            collisionFrame.current = undefined;
            setDraggedKey(undefined);
          }}
          onDragStart={({ active }) => {
            releasedRank.current = undefined;
            setDraggedKey(String(active.id));
          }}
          onDragEnd={({ active }) => {
            collisionFrame.current = undefined;
            setDraggedKey(undefined);
            const rank = releasedRank.current;
            if (rank === undefined) return;
            const key = String(active.id);
            if (rank.before === undefined && hasMore) {
              releasedRank.current = undefined;
              void onLoadMore(key);
            } else if (!move(key, rank)) {
              releasedRank.current = undefined;
            }
          }}
          sensors={sensors}
        >
          <SortableContext items={issueKeys} strategy={verticalListSortingStrategy}>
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
                          {...heldPress(index === 0, () => moveRow(key, -1))}
                          refused={index === 0 ? "This issue is first in the list." : undefined}
                          data-rank-step="up"
                          icon="chevron-up"
                          label={`Move ${key} up`}
                          variant="secondary-small"
                        />
                        <IconButton
                          {...heldPress(!hasMore && index === rows.length - 1, () =>
                            moveRow(key, 1)
                          )}
                          refused={
                            !hasMore && index === rows.length - 1
                              ? "This issue is last in the list."
                              : undefined
                          }
                          data-rank-step="down"
                          icon="chevron-down"
                          label={`Move ${key} down`}
                          variant="secondary-small"
                        />
                      </span>
                    }
                    index={index}
                    measure={measure}
                    row={row}
                  />
                );
              }}
            </DataTable>
          </SortableContext>
          <DragOverlay dropAnimation={null}>
            {dragged === undefined ? null : (
              <div
                aria-hidden="true"
                className="truncate rounded-lg border border-line bg-canvas px-3 py-2 text-sm shadow-lg"
                data-testid="ranked-issue-drag-preview"
              >
                {dragged.key} {dragged.title}
              </div>
            )}
          </DragOverlay>
        </DndContext>
        {moreError === undefined ? (
          <ShowMore
            controlRef={pageControlRef}
            fetching={loadingMore}
            hasMore={hasMore}
            onFetch={onLoadMore}
            onPagePress={(control) => {
              pagePress.current = {
                control,
                last: issues.at(-1)?.key,
                landing: watchPagePress((into) => into === section.current),
              };
              onPagePress(control);
              keepPlace();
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

function IssuesAcross({
  viewer,
  fallbackFocus,
}: {
  viewer: string;
  fallbackFocus: RefObject<HTMLHeadingElement | null>;
}): ReactNode {
  const list = useMemo(() => issuesAcrossList(viewer), [viewer]);
  const listKey = list.queryKey;
  const {
    accessEpoch,
    checkIdentity,
    error: moveError,
    isViewer,
    move: sendMove,
    pending,
    waitForIdentity,
    waitForMoves,
  } = useListMoves(listKey, viewer);
  const client = useQueryClient();
  const [, drawAgain] = useReducer((drawn: number) => drawn + 1, 0);
  const stood = useRef(false);
  useLayoutEffect(() => {
    if (stood.current) drawAgain();
    stood.current = true;
    return () => client.removeQueries({ exact: true, queryKey: listKey });
  }, [client, listKey]);
  const [gone, setGone] = useState<{ readonly at: number; readonly keys: ReadonlySet<string> }>({
    at: 0,
    keys: NO_KEYS,
  });
  const [refusedAt, setRefusedAt] = useState<number>();
  const rowGone = useCallback(
    (key: string) => {
      const at = client.getQueryState(listKey)?.dataUpdatedAt ?? 0;
      setGone((kept) => ({ at, keys: new Set([...(kept.at === at ? kept.keys : []), key]) }));
    },
    [client, listKey]
  );
  const rowReadFailed = useCallback(
    () => setRefusedAt(client.getQueryState(listKey)?.dataUpdatedAt),
    [client, listKey]
  );
  const [pagingMoveStopped, setPagingMoveStopped] = useState(false);
  const watchPageRecovery = useDelayedFocus();
  const region = useRef<HTMLDivElement>(null);
  const retry = useRef<HTMLButtonElement>(null);
  const watchStay = useDelayedFocus();
  const stay = useRef<AbortController | undefined>(undefined);
  const keepPlace = useCallback(() => {
    stay.current = watchStay(
      (into) => into === fallbackFocus.current || region.current?.contains(into) === true
    );
  }, [fallbackFocus, watchStay]);
  const tableGone = useRef(true);
  const recovering = useRef<AbortController | undefined>(undefined);
  const heldFocus = useRef<Element | null>(null);
  const placeLostFocus = (): boolean => {
    const landing = stay.current;
    const pressed = landing !== undefined && !landing.signal.aborted;
    const left = heldFocus.current;
    if (recovering.current?.signal.aborted === false || (!pressed && left?.isConnected !== false)) {
      return false;
    }
    if (!tableGone.current || !focusLost()) return false;
    const target = retry.current?.isConnected === true ? retry.current : fallbackFocus.current;
    if (target === null) return false;
    target.focus({ preventScroll: true });
    if (target === fallbackFocus.current) {
      heldFocus.current = null;
      stay.current = undefined;
      landing?.abort();
    }
    return document.activeElement === target;
  };
  useFocusLossOwner(region, placeLostFocus);
  const [recoveryFocus, setRecoveryFocus] = useState<PageRecoveryFocus>();
  const issues = useInfiniteQuery({
    ...list,
    queryFn: async ({ pageParam, signal }): Promise<IssuesPage> => {
      const read = sameRead();
      const moving = waitForMoves();
      if (moving !== undefined) await moving;
      const checking = waitForIdentity();
      if (checking !== undefined) await checking;
      while (!focusManager.isFocused()) await pageShown(signal);
      if (!isViewer()) throw new Error("The list's sign-in changed.");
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
      if (!isViewer()) throw new Error("The list's sign-in changed.");
      return issuesPageOf(page, pageParam);
    },
    refetchOnWindowFocus: false,
    retry: (count, cause) =>
      client.getQueryData(listKey) === undefined &&
      !continuationRefused(cause) &&
      !isReadRefusal(cause) &&
      queryRetry(count, cause),
    staleTime: 0,
  });
  const shownAt = accessEpoch.current;
  const move = (key: string, rank: NeighbourRank) => {
    const sent = issues.data !== undefined && sendMove(key, rank, issues.data, shownAt);
    if (sent) setPagingMoveStopped(false);
    return sent;
  };
  const { fetchNextPage, refetch } = issues;
  const loadMore = useCallback<LoadMore>(
    async (pressedOn) => {
      const read = sameRead();
      const landing = pressedOn === undefined ? undefined : watchPageRecovery(() => false);
      if (landing !== undefined) recovering.current = landing;
      const moving = waitForMoves();
      if (moving !== undefined) await moving;
      const state = client.getQueryState(listKey);
      if (!isViewer() || state?.data === undefined) {
        landing?.abort();
        return;
      }
      if (pressedOn !== undefined) setPagingMoveStopped(false);
      const nextPage = () =>
        read(() => fetchNextPage({ cancelRefetch: false, throwOnError: true }));
      try {
        const result = await nextPage();
        if (
          isViewer() &&
          state.fetchStatus !== "idle" &&
          result.hasNextPage &&
          (result.data?.pages.length ?? 0) <= state.data.pages.length
        ) {
          await nextPage();
        }
      } catch (cause) {
        if (pressedOn !== undefined && isViewer() && continuationRefused(cause)) {
          setPagingMoveStopped(true);
          if (landing !== undefined && !landing.signal.aborted) {
            setRecoveryFocus({ key: pressedOn, from: state.data, landing });
            return;
          }
        }
      }
      landing?.abort();
    },
    [client, fetchNextPage, isViewer, listKey, waitForMoves, watchPageRecovery]
  );
  const keptRows = useMemo(() => listedIssues(issues.data?.pages ?? []), [issues.data]);
  const goneKeys = gone.at === issues.dataUpdatedAt ? gone.keys : NO_KEYS;
  const rows = useMemo(
    () => keptRows.filter(({ closed_at, key }) => closed_at == null && !goneKeys.has(key)),
    [goneKeys, keptRows]
  );
  const rowReadRefused = refusedAt !== undefined && refusedAt === issues.dataUpdatedAt;
  useRankedRowRefreshes(
    listKey,
    rows,
    issues.isFetching,
    accessEpoch,
    isViewer,
    waitForMoves,
    rowGone,
    rowReadFailed
  );
  const tokenRefused = continuationRefused(issues.error);
  const callerRefused =
    issues.error instanceof ApiError && issues.error.code === "PAGE_TOKEN_CALLER";
  const accessLost = lostListAccess(issues.error);
  const restartedAt = useRef<number | undefined>(undefined);
  const restart = useCallback(
    async (confirmViewer = false) => {
      const read = sameRead();
      if ((confirmViewer || waitForIdentity() !== undefined) && !(await checkIdentity())) return;
      if (isViewer()) await read(() => client.resetQueries({ exact: true, queryKey: listKey }));
    },
    [checkIdentity, client, isViewer, listKey, waitForIdentity]
  );
  useEffect(() => {
    if (tokenRefused && restartedAt.current === undefined) {
      restartedAt.current = issues.data?.pages.length ?? 0;
      void readingAs(backgroundRead(), () => restart(callerRefused));
    } else if (
      issues.isSuccess &&
      (issues.data.pages.length > (restartedAt.current ?? 0) || !issues.hasNextPage)
    ) {
      restartedAt.current = undefined;
    }
  }, [callerRefused, issues.data, issues.hasNextPage, issues.isSuccess, restart, tokenRefused]);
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
    ((issues.hasNextPage ? keptRows.length >= total : keptRows.length !== total) ||
      issues.data?.pages.some((page) => page.total !== total) === true);
  const visibleTotal =
    total === undefined || accessLost || tokenRefused || wrongTotal
      ? undefined
      : total - (keptRows.length - rows.length);
  const listFailed = accessLost || wrongTotal || (total === undefined && issues.isError);
  tableGone.current = tokenRefused || listFailed || visibleTotal === undefined;
  useLayoutEffect(() => {
    placeLostFocus();
  });
  useLayoutEffect(() => {
    if (
      tokenRefused ||
      !listFailed ||
      recoveryFocus === undefined ||
      recoveryFocus.landing.signal.aborted
    ) {
      return;
    }
    recoveryFocus.landing.abort();
    fallbackFocus.current?.focus({ preventScroll: true });
  }, [fallbackFocus, listFailed, recoveryFocus, tokenRefused]);
  const moreError = issues.isFetchNextPageError ? issues.error : undefined;
  const refetchError = issues.isRefetchError ? issues.error : undefined;
  const moveNotice =
    moveError ??
    (pagingMoveStopped
      ? "Could not load the next page. Try again after the list reloads."
      : undefined);

  return (
    <div
      onBlurCapture={({ relatedTarget }) => {
        if (relatedTarget !== null && region.current?.contains(relatedTarget) !== true) {
          heldFocus.current = null;
        }
      }}
      onFocusCapture={({ target }) => {
        heldFocus.current = target;
      }}
      ref={region}
    >
      <p className={`text-sm ${textSecondaryOnCanvas}`} role="status">
        {visibleTotal === undefined
          ? null
          : `${rows.length === visibleTotal ? "" : `Showing ${rows.length} of `}${visibleTotal} ${visibleTotal === 1 ? "open issue" : "open issues"} in board order, across every project you can see.`}
      </p>
      {moveNotice === undefined ? null : (
        <p className={`mb-2 text-sm ${dangerText}`} role="alert">
          {moveNotice}
        </p>
      )}
      {tokenRefused || listFailed ? (
        <QueryError
          error={tokenRefused ? undefined : issues.error}
          message="Could not load open issues."
          onRetry={() =>
            tokenRefused || wrongTotal || waitForIdentity() !== undefined
              ? restart(callerRefused)
              : refetch()
          }
          retrying={issues.isFetching}
          retryRef={retry}
        />
      ) : visibleTotal === undefined ? (
        <LoadingSkeleton label="Loading open issues" />
      ) : (
        <>
          {refetchError === undefined && !rowReadRefused ? null : (
            <QueryError
              error={refetchError}
              message="Could not load open issues."
              onRetry={() => refetch()}
              retrying={issues.isFetching}
              retryRef={retry}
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
            fallbackFocus={fallbackFocus}
            keepPlace={keepPlace}
            pending={pending}
            pageCount={issues.data?.pages.length ?? 0}
            recoveryFocus={issues.data !== recoveryFocus?.from ? recoveryFocus : undefined}
            total={visibleTotal}
          />
        </>
      )}
    </div>
  );
}

export function IssuesAcrossPage(): ReactNode {
  const heading = useRef<HTMLHeadingElement>(null);
  useDocumentTitle("Issues · Dispatch");
  const identity = useQuery(whoAmIQuery());
  const viewer = isUnauthorized(identity.error) ? undefined : identity.data?.login;
  return (
    <section className="min-w-0">
      <header className="mb-3 flex min-h-12 items-center">
        <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} ref={heading} tabIndex={-1}>
          Issues
        </h1>
      </header>
      {viewer === undefined ? (
        <LoadingSkeleton label="Loading open issues" />
      ) : (
        <IssuesAcross key={viewer} viewer={viewer} fallbackFocus={heading} />
      )}
    </section>
  );
}
