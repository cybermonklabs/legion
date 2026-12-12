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

/** The clock a view's Closed window is read against (`useTabReads`): its project and address
 *  (`scope`), the Closed filter, the moment the window's read runs to (`now`), and, while the
 *  read the hour's step moved on to is out, the moment of the read whose rows stay on screen
 *  until it answers (`from`). */
interface HeldClock {
  readonly scope: string;
  readonly closed: string | undefined;
  readonly now: number;
  readonly from?: number;
}

/** `clock` moved on to `now` by the hour's step of a rolling window: the read runs to `now`, and
 *  the rows on screen stay those of the read they came from until the new read answers, however
 *  many steps come before it does. */
function stepped(clock: HeldClock, now: number): HeldClock {
  return { ...clock, now, from: clock.from ?? clock.now };
}

/** The done issues a view reads (`DoneRead`) with its Closed filter `closed` read against the
 *  clock `nowMs`, one object while what it reads stays (a memo): none for a view that lists no
 *  done issue (`lists`), or with no such clock. `pageRead` reads a page, `offset` and `size`. */
function useDoneRead(
  lists: boolean,
  pageRead: boolean,
  closed: string | undefined,
  nowMs: number | undefined,
  offset: number,
  size: number
): DoneRead | undefined {
  const window = nowMs === undefined ? undefined : readWindow(closed, nowMs);
  const from = window?.from;
  const to = window?.to;
  const rolling = window?.rolling;
  return useMemo<DoneRead | undefined>(() => {
    if (!lists || nowMs === undefined) return undefined;
    const held =
      from === undefined || to === undefined || rolling === undefined
        ? undefined
        : { from, to, rolling };
    return pageRead
      ? { kind: "page", window: held, offset, size }
      : { kind: "all", window: held, nowMs };
  }, [lists, pageRead, from, to, rolling, offset, size, nowMs]);
}

/**
 * What a view of the Issues tab of `project` reads, and how far each read is (the spec's Loading
 * section). A view reads the open listing unless its Status filter picks Done alone, and the done
 * issues where it picks Done or no status: one page of them while the table shows it sorted by
 * Closed, newest first, and narrowed by nothing but a Closed window, and every done issue the
 * window holds otherwise (`DoneRead`). In a project with a Legion daemon (`hasLegion`) it reads
 * the board, and a view whose rows the board decides (`narrowsByBoard`), or with a Legion sort or
 * grouping, waits for it; one whose filter, sort or grouping reads facts waits for the facts of
 * its done rows too. It never lists rows, or a count, from a read that has not answered. The
 * hour's step of a rolling Closed window is no new narrowing: while its read is out, the view
 * keeps the rows of the read before it, and their clock, on screen rather than its loading state,
 * and a failed read of the step keeps them there, with its error and Retry, rather than its
 * failure state.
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
  // timers are held back. That step moves the read on, and the read it moved on from stays on
  // screen until the new one, and the items read of its rows, have answered (`HeldClock`'s
  // `from`): its rows, their facts, and the clock the table, its facet counts and the tab counts
  // resolve the window against (`closedAt` below). A failed read of the step keeps them there, as
  // a failed read of the listing keeps the rows it had, with the error and its Retry over them. So
  // the rows and what is counted of them move together, once an hour and only on an answer, and
  // the step takes no reader's place: no loading state, no failure state, and the same table. A
  // change of the Closed filter moves no rows on that way: its read shows the loading state until
  // it answers.
  const scope = `${project}\n${params.toString()}`;
  const [clock, setClock] = useState<HeldClock>(() => ({ closed, now: Date.now(), scope }));
  const drawnAt = Date.now();
  const rolling = readWindow(closed, drawnAt)?.rolling === true;
  let held = clock;
  if (clock.closed !== closed || clock.scope !== scope)
    held = {
      closed,
      now: clock.closed !== closed || hourOf(drawnAt) !== hourOf(clock.now) ? drawnAt : clock.now,
      scope,
    };
  else if (rolling && hourOf(drawnAt) !== hourOf(clock.now)) held = stepped(clock, drawnAt);
  if (held !== clock) setClock(held);
  const readAt = held.now;
  useEffect(() => {
    if (!rolling) return;
    const boundary = setTimeout(
      () => setClock((was) => stepped(was, Date.now())),
      (hourOf(readAt) + 1) * HOUR_MS - Date.now()
    );
    return () => clearTimeout(boundary);
  }, [rolling, readAt]);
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
  // The page on screen, for a view whose done rows are read a page at a time.
  const offset = pageRead ? view.page * view.pageSize : 0;
  const size = pageRead ? view.pageSize : 0;
  const done = useDoneRead(listings.done, pageRead, closed, readAt, offset, size);
  // The same read at the clock the hour's step moved on from, while the step's read is out.
  const steppedFrom = useDoneRead(listings.done, pageRead, closed, held.from, offset, size);
  const rows = useProjectTableItems(project, {
    reads: { open: readsOpen, done, legion: hasLegion, steppedFrom },
    registry,
    viewer,
  });
  const { board, doneRead, issues, itemsStatus, doneHeld } = rows;
  // The step is over once its reads have answered: from then on the window is read against the
  // new read's own clock. One that failed ends it only where no answer of the read it moved on
  // from is at hand to keep on screen.
  if (held.from !== undefined && !doneHeld) setClock({ closed, now: readAt, scope });
  const closedAt = held.from !== undefined && doneHeld ? held.from : readAt;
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
    (!readsOpen && done !== undefined && doneRead.isPending && !doneHeld) ||
    (boardWaits && board.isPending) ||
    (factsWait && itemsStatus === "pending");
  const failed =
    !loading &&
    ((readsOpen && issues.isError && issues.data === undefined) ||
      (!readsOpen && done !== undefined && doneRead.isError && !rows.doneLoaded) ||
      userState.isError);
  // A failed read of a listing leaves the rows uncounted (`listingError`), but for the step's done
  // read whose stepped-from answer stands in for it (`doneHeld`): the rows on screen, and each
  // count of them, are of that read, which answered.
  const uncounted =
    (readsOpen && issues.isError) || (done !== undefined && doneRead.isError && !rows.doneHeld);
  // The board read failed with no answer to draw from, on a view that waits for it: a failed
  // read of a board the page already holds is a background one, and the view draws on.
  const boardFailed = boardWaits && board.isError && board.data === undefined;
  const legionFailed =
    !loading && !failed && (boardFailed || (factsWait && itemsStatus === "error"));
  const loaded = !loading && !failed && !legionFailed;
  return {
    ...rows,
    /** The clock the Closed window of the rows on screen was read against, held while the Closed
     *  filter stays, and moved on at each hour for a rolling window once that hour's read has
     *  answered, so the table's Closed filter, its facet counts and the tab counts resolve the
     *  window against the same moment as the read whose rows they show. */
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
    counted: loaded && !uncounted && (done === undefined || rows.doneLoaded),
    /** Every listing the view reads has answered. */
    listingIn: (!readsOpen || issues.data !== undefined) && (done === undefined || rows.doneLoaded),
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
