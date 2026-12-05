import { useEffect, useMemo, useState } from "react";
import { UnsortedPageError } from "../../api/queries";
import { HOUR_MS, readWindow } from "../../lib/closed-window";
import type { TableAddress } from "../../lib/page-address";
import type { AgentRegistry } from "../refs/agent-registry";
import type { IssueFiltersState } from "./issue-filters";
import { narrowsByBoard } from "./issues-tab-counts";
import { type DoneRead, listingsOf, useProjectTableItems } from "./issues-table-data";
import { ALL_ROWS, FACTS_COLUMNS, isBoardFedColumn, type View } from "./issues-table-model";
import { picksOf } from "./issues-table-state";

/** The hour `ms` falls in, counted from the epoch: a rolling window's read holds for one. */
const hourOf = (ms: number) => Math.floor(ms / HOUR_MS);

/**
 * What a view of the Issues tab of `project` reads, and how far each read is (the spec's Loading
 * section). A view reads the open listing unless its Status filter picks Done alone, and the done
 * issues where it picks Done or no status: one page of them while the table shows it sorted by
 * Closed, newest first, and narrowed by nothing but a Closed window, and every done issue the
 * window holds otherwise (`DoneRead`). In a project with a Legion daemon (`hasLegion`) it reads
 * the board, and a view whose rows the board decides (`narrowsByBoard`), or with a Legion sort or
 * grouping, waits for it; one whose filter, sort or grouping reads facts waits for the facts of
 * its done rows too. It never lists rows, or a count, from a read that has not answered.
 */
export function useTabReads({
  address,
  excluded,
  flags,
  hasLegion,
  onBoard,
  project,
  registry,
  userState,
  viewer,
}: {
  address: TableAddress<View>;
  /** The trees the view leaves out (`exclude_tree`). */
  excluded: readonly string[];
  flags: IssueFiltersState;
  hasLegion: boolean;
  /** The view draws the Board, which reads every done issue rather than a page. */
  onBoard: boolean;
  project: string;
  registry: AgentRegistry;
  /** The read of the reader's read state, which every view waits for. */
  userState: { readonly isPending: boolean; readonly isError: boolean };
  viewer: string | undefined;
}) {
  const { params, view } = address;
  const { sorting, grouping, filters, search } = view;
  const statusPicks = picksOf(filters, "status");
  const listings = listingsOf(statusPicks);
  const readsOpen = listings.open;
  const closedValue = filters.find((filter) => filter.id === "closed")?.value;
  const closed = typeof closedValue === "string" ? closedValue : undefined;
  // The clock a window is read against, held while the Closed filter stays, so a rolling
  // window's read, the table's Closed filter, its facet counts and the tab counts share one clock
  // until the reader changes the window. A rolling window's clock moves to now at each hour
  // boundary the page's clock crosses, the moment its read's first hour (`hourStart`) moves on:
  // at a timer set for the boundary, and at the first draw after it, since a background tab's
  // timers are held back. So the read and the rows it lists move together, once an hour.
  const [clock, setClock] = useState(() => ({ closed, now: Date.now() }));
  const drawnAt = Date.now();
  const rolling = readWindow(closed, drawnAt)?.rolling === true;
  let closedAt = clock.now;
  if (clock.closed !== closed || (rolling && hourOf(drawnAt) !== hourOf(clock.now))) {
    closedAt = drawnAt;
    setClock({ closed, now: closedAt });
  }
  useEffect(() => {
    if (!rolling) return;
    const boundary = setTimeout(
      () => setClock({ closed, now: Date.now() }),
      (hourOf(closedAt) + 1) * HOUR_MS - Date.now()
    );
    return () => clearTimeout(boundary);
  }, [rolling, closed, closedAt]);
  const closedWindow = readWindow(closed, closedAt);
  const firstSort = sorting[0];
  const pageRead =
    !onBoard &&
    statusPicks.length === 1 &&
    statusPicks[0] === "done" &&
    sorting.length === 1 &&
    firstSort?.id === "closed" &&
    firstSort.desc &&
    search === "" &&
    grouping.length === 0 &&
    view.pageSize !== ALL_ROWS &&
    !flags.needsYou &&
    !flags.unread &&
    view.selection === null &&
    filters.every((filter) => filter.id === "status" || filter.id === "closed") &&
    excluded.length === 0;
  const windowFrom = closedWindow?.from;
  const windowTo = closedWindow?.to;
  const windowRolling = closedWindow?.rolling;
  // The page on screen, for a view whose done rows are read a page at a time.
  const offset = pageRead ? view.page * view.pageSize : 0;
  const size = pageRead ? view.pageSize : 0;
  const done = useMemo<DoneRead | undefined>(() => {
    if (!listings.done) return undefined;
    const held =
      windowFrom === undefined || windowTo === undefined || windowRolling === undefined
        ? undefined
        : { from: windowFrom, to: windowTo, rolling: windowRolling };
    return pageRead
      ? { kind: "page", window: held, offset, size }
      : { kind: "all", window: held, nowMs: closedAt };
  }, [listings.done, pageRead, windowFrom, windowTo, windowRolling, offset, size, closedAt]);
  const rows = useProjectTableItems(project, {
    reads: { open: readsOpen, done, legion: hasLegion },
    registry,
    viewer,
  });
  const { board, doneRead, issues, itemsStatus, listingError } = rows;
  const reading = [...filters.map(({ id }) => id), ...sorting.map(({ id }) => id), ...grouping];
  const boardWaits =
    hasLegion && (narrowsByBoard(filters, excluded) || reading.some(isBoardFedColumn));
  const factsWait =
    hasLegion &&
    done !== undefined &&
    (reading.some((id) => FACTS_COLUMNS.includes(id)) || excluded.length > 0);
  const loading =
    (readsOpen && issues.isPending) ||
    userState.isPending ||
    (!readsOpen && done !== undefined && doneRead.isPending) ||
    (boardWaits && board.isPending) ||
    (factsWait && itemsStatus === "pending");
  const failed =
    !loading &&
    ((readsOpen && issues.isError && issues.data === undefined) ||
      (!readsOpen && done !== undefined && doneRead.isError && doneRead.data === undefined) ||
      userState.isError);
  // The board read failed with no answer to draw from, on a view that waits for it: a failed
  // read of a board the page already holds is a background one, and the view draws on.
  const boardFailed = boardWaits && board.isError && board.data === undefined;
  const legionFailed =
    !loading && !failed && (boardFailed || (factsWait && itemsStatus === "error"));
  const loaded = !loading && !failed && !legionFailed;
  return {
    ...rows,
    /** The clock the Closed window was read against, held while the Closed filter stays, and
     *  moved on at each hour for a rolling window, so the table's Closed filter, its facet counts
     *  and the tab counts resolve the window against the same moment as its read. */
    closedAt,
    statusPicks,
    readsOpen,
    done,
    /** Of the Legion reads the view waits for, the board's is the one that failed
     *  (`legionFailed`), rather than the facts'. */
    boardFailed,
    loading,
    failed,
    legionFailed,
    loaded,
    /** The rows the table waits on are in, which the counts it draws count. */
    counted: loaded && listingError === undefined && (done === undefined || rows.doneLoaded),
    /** Every listing the view reads has answered. */
    listingIn:
      (!readsOpen || issues.data !== undefined) &&
      (done === undefined || doneRead.data !== undefined),
    /** Done's page read failed on an answer the server did not sort (`UnsortedPageError`). */
    unsorted: done !== undefined && doneRead.error instanceof UnsortedPageError,
    /** The view the reader picked, and whether its first draw is whole. In a project with a
     *  Legion daemon the board's first snapshot is part of it: Open sorts by Queue and draws its
     *  rows before the board answers, and the snapshot sorts them again. So the commit that
     *  draws the snapshot is the view's first draw too, as a change of view is: the table starts
     *  at its top and the anchor holds nothing for it, and Open starts with the Queue sort's
     *  first row (R11). */
    viewKey:
      hasLegion && board.data === undefined ? `${params.toString()}\nno board` : params.toString(),
  };
}
