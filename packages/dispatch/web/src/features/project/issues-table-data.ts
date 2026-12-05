import { hashKey, useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  advancesIssuesQuery,
  legionBoardQuery,
  legionItemsQuery,
  projectDoneIssuesQuery,
  projectDonePageQuery,
  projectIssuesQuery,
  sameDoneWindow,
} from "../../api/queries";
import type { IssueSummary, LegionBoardResponse } from "../../api/types";
import type { ClosedWindow } from "../../lib/closed-window";
import { claimIsTakeable } from "../issue/ClaimChip";
import { useAgentText } from "../refs/AgentName";
import type { AgentRegistry } from "../refs/agent-registry";
import { openIssueStatuses } from "./board-model";
import { itemsWindows, type LegionFacts, listedDoneRows } from "./issues-legion";
import { buildItems, type LegionReads, type ReadStatus } from "./issues-table-model";

/**
 * What a table lists. A project's table, its Issues tab, lists that project's issues; a scoped
 * table lists the issues that advance one priority (`AdvancesListing`). A priority belongs to no
 * project, so a scoped table lists the work of every project and stands on none of them: it can
 * make no write that names a project, and it offers none (`issues-table-actions.ts`).
 */
export type IssueListing = { readonly project: string } | AdvancesListing;

/**
 * The issues of every project the server narrows by what they advance: one priority's id, or
 * `none` for the work that advances no live priority and `any` for the work that advances one.
 * The server narrows the listing by it (`GET /api/v1/issues?advances=<id>`). `statuses`, where
 * it is set, is the whole of what the listing holds - the issues standing in one of those
 * statuses, which is how the priorities page asks for each of its two faults (see
 * `answeredWhole` for when its open read is every row of it). `own` keeps the issues whose own
 * row names what they advance, and leaves out those that inherit it from an issue above them.
 * `moved` asks for the time each row standing in backlog or icebox was moved there and who moved
 * it.
 */
export type AdvancesListing = {
  readonly advances: string;
  readonly own?: boolean;
  readonly statuses?: readonly string[];
  readonly moved?: boolean;
};

/**
 * Whether a listing's one open read (`open: true`) answers every row its table can show, so the
 * table never reads the closed issues beside it: a listing that names its statuses, every one of
 * them open. A listing whose statuses include `done` holds closed issues the open read leaves
 * out, and a listing that names no status holds every closed issue it has: its table reads its
 * whole listing once the reader lets closed issues through.
 */
export function answeredWhole(listing: AdvancesListing): boolean {
  return (
    listing.statuses?.every((status) =>
      (openIssueStatuses as readonly string[]).includes(status)
    ) === true
  );
}

/**
 * Whether a listing can hold an issue in Legion's queue, the one row a row's Start next acts on:
 * an issue is queued only while it stands in `todo` (`isQueued`), so a listing that names its
 * statuses without `todo` - each fault list of the priorities page - never holds one, and its
 * table draws no column for that action, which would stand empty on every row.
 */
export function listsQueued(listing: IssueListing): boolean {
  return (
    !("advances" in listing) || listing.statuses === undefined || listing.statuses.includes("todo")
  );
}

/** The name what a table keeps of its listing is held under: the action a reload interrupted.
 *  Two listings of different rows never share one. */
export const listingName = (listing: IssueListing): string =>
  "project" in listing
    ? listing.project
    : [
        `advances:${listing.advances}`,
        ...(listing.own ? ["own"] : []),
        ...(listing.statuses ?? []),
      ].join(":");

/** Which listings a view reads by the picks of its Status filter (the spec's Loading section):
 *  the open listing unless it picks Done alone, and the done issues where it picks Done or no
 *  status. */
export function listingsOf(statusPicks: readonly string[]): {
  readonly open: boolean;
  readonly done: boolean;
} {
  return {
    open: statusPicks.length === 0 || statusPicks.some((status) => status !== "done"),
    done: statusPicks.length === 0 || statusPicks.includes("done"),
  };
}

/**
 * Which done issues a view of the Issues tab reads (the spec's Loading section): one page of
 * them in their close order, newest first (`page`), while the view is sorted by Closed and
 * narrowed by nothing but a Closed window; else every done issue the window holds (`all`), which
 * the browser sorts, narrows and pages. `window` is the view's Closed window, none for every done
 * issue. `nowMs` is the clock the caller holds, which the items of a read of every done row run
 * to.
 */
export type DoneRead =
  | {
      readonly kind: "page";
      readonly window: ClosedWindow | undefined;
      readonly offset: number;
      readonly size: number;
    }
  | { readonly kind: "all"; readonly window: ClosedWindow | undefined; readonly nowMs: number };

/** What a view of the Issues tab reads beside the project's open issues. */
export interface ProjectReads {
  /** The view lists open issues: the open listing is read. A view that lists only done issues
   *  reads no open row. */
  readonly open: boolean;
  /** The done issues the view lists, or undefined for a view that lists none. The caller holds
   *  one object per read (a memo), since the rows and their facts are derived from it. */
  readonly done: DoneRead | undefined;
  /** The project has a Legion daemon: its board is read, and the items of the done rows the
   *  board's map does not hold once the board has answered. */
  readonly legion: boolean;
  /** `done` as it stood before the hour's step moved its rolling Closed window on
   *  (`useTabReads`), while the reads the step moved on to are out: the read whose answer stays on
   *  screen, its rows, their facts and what is counted of them, until `done`'s read and the items
   *  read of its rows have answered, through a failure of either, so the step takes no reader's
   *  place. Unset for any other change of `done`, whose rows wait for its own read under the
   *  view's loading state. */
  readonly steppedFrom?: DoneRead;
}

const NO_ISSUES: readonly IssueSummary[] = [];
const NO_FACTS: Readonly<Record<string, LegionFacts>> = {};

/** How long a close waits before the items are read once more, where the read the close started
 *  held no row for it: a stored facts row is never more than 60 s behind the event that changed
 *  it (dispatch://INFRA-2916's R21). */
export const CLOSE_ITEMS_AGAIN_MS = 60_000;

/** The rows of `all` as a table draws them (`buildItems`), with the names the agents go by. A row
 *  is free where nobody holds its claim or the server would hand the claim over
 *  (`claimIsTakeable`, against `registry`). `legion` is a project's Legion reads, where it has a
 *  daemon. */
function useBuiltItems(
  all: readonly IssueSummary[],
  registry: AgentRegistry,
  viewer: string | undefined,
  legion?: LegionReads
) {
  const text = useAgentText();
  return useMemo(
    () =>
      buildItems(
        all,
        text.label,
        (issue) => issue.claim === null || claimIsTakeable(issue.claim, registry),
        { legion, viewer }
      ),
    [all, text, registry, legion, viewer]
  );
}

/**
 * A project's issues as a view of its Issues tab shows them: the open listing once, unless the
 * view lists only done issues, and the done issues the view lists (`DoneRead`), never the full
 * listing. The open rows come first, then the done ones, as the listing's own order has them. A
 * Done read with a window none of whose rows carries `closed_at` lists none of them
 * (`listedDoneRows`), and a page read whose answer does not name its sort fails
 * (`UnsortedPageError`). In a project with a Legion daemon the board is read, and the facts of
 * the listed done rows its map does not hold come from the items of `legion-work-time` over
 * their close days, read once the board has answered; items of rows the view does not list are
 * dropped. While the reads the hour's step of a rolling Closed window moved on to are out, and
 * after one of them failed, the answers of the read it moved on from, and of its items read, stay
 * (`steppedFrom`, `steppedFromShown`).
 */
export function useProjectTableItems(
  project: string,
  {
    reads,
    registry,
    viewer,
  }: { reads: ProjectReads; registry: AgentRegistry; viewer?: string | undefined }
) {
  const done = reads.done;
  const stepped = reads.steppedFrom;
  // A view that reads its done rows a page at a time.
  const paged = done?.kind === "page";
  // The read the hour's step moved on from (`steppedFrom`), in either form: observed with no read
  // of its own, so its answer stays at hand, and on screen, until the next hour's reads have
  // answered, and its key, the one read whose answer a read of the next hour keeps meanwhile.
  const steppedPageRead = projectDonePageQuery(project, {
    offset: stepped?.kind === "page" ? stepped.offset : 0,
    size: stepped?.kind === "page" ? stepped.size : 0,
    window: stepped?.window,
  });
  const steppedEveryRead = projectDoneIssuesQuery(project, stepped?.window);
  const steppedPage = useQuery({ ...steppedPageRead, enabled: false });
  const steppedEvery = useQuery({ ...steppedEveryRead, enabled: false });
  const steppedKey =
    stepped === undefined
      ? undefined
      : hashKey(stepped.kind === "page" ? steppedPageRead.queryKey : steppedEveryRead.queryKey);
  const steppedData =
    stepped === undefined
      ? undefined
      : stepped.kind === "page"
        ? steppedPage.data
        : steppedEvery.data;
  const everyDone = useQuery({
    ...projectDoneIssuesQuery(project, done?.window),
    placeholderData: (previous, previousQuery) =>
      previousQuery !== undefined && hashKey(previousQuery.queryKey) === steppedKey
        ? previous
        : undefined,
    enabled: done?.kind === "all",
  });
  const pageRead = projectDonePageQuery(project, {
    offset: done?.kind === "page" ? done.offset : 0,
    size: done?.kind === "page" ? done.size : 0,
    window: done?.window,
  });
  const donePage = useQuery({
    ...pageRead,
    // A step of the pager keeps the page on screen until the next one answers: a read of the
    // same window (`sameDoneWindow`), and so does the hour's step of a rolling window, from the
    // read it moved on from (`steppedKey`). A read of another window keeps nothing of the last
    // one, whose rows and `total` are not this window's: the view shows its loading state until
    // it answers.
    placeholderData: (previous, previousQuery) =>
      previousQuery !== undefined &&
      (sameDoneWindow(previousQuery.queryKey, pageRead.queryKey) ||
        hashKey(previousQuery.queryKey) === steppedKey)
        ? previous
        : undefined,
    enabled: paged,
  });
  const doneRead = paged ? donePage : everyDone;
  // The done read failed with no answer of its own. A failed read of the listing keeps the rows it
  // had, so where it is the hour's step's read, the stepped-from read's answer, if at hand, stays
  // on screen in its place, as it did while the read was out, until a read of the next hour
  // answers (its Retry's).
  const doneFailed = doneRead.isError && doneRead.data === undefined;
  // The next hour's done read is out, or failed, and what stands in for it is the stepped-from
  // read's answer. The pager's placeholder keeps a read of the next hour's window, which a step of
  // the pager after the step's done read answered asks for: its page of the stepped-from read was
  // never read, so it holds no answer.
  const doneHeld =
    stepped !== undefined &&
    steppedData !== undefined &&
    (doneRead.isPlaceholderData || doneFailed);
  // The stepped-from read's answer stands in for a next hour's done read that failed: the rows of
  // the done read, and a page's `total`, are its own.
  const failedHeld = doneHeld && doneFailed;
  const doneLoaded = done !== undefined && (doneRead.data !== undefined || doneHeld);
  const openIssues = useQuery({ ...projectIssuesQuery(project, true), enabled: reads.open });
  const board = useQuery({ ...legionBoardQuery(project), enabled: reads.legion });

  const openRows = reads.open ? openIssues.data : NO_ISSUES;
  const steppedIssues =
    stepped === undefined
      ? undefined
      : stepped.kind === "page"
        ? steppedPage.data === undefined
          ? undefined
          : (steppedPage.data.issues ?? NO_ISSUES)
        : steppedEvery.data;
  const readRows = failedHeld
    ? steppedIssues
    : paged
      ? donePage.data === undefined
        ? undefined
        : (donePage.data.issues ?? NO_ISSUES)
      : everyDone.data;
  // Of what `done` is, only whether there is one and whether it has a window, so the rows a step
  // keeps on screen stay the same rows.
  const listsDone = done !== undefined;
  const windowed = done?.window !== undefined;
  const doneRows = useMemo(
    () => (!listsDone || readRows === undefined ? NO_ISSUES : listedDoneRows(readRows, windowed)),
    [listsDone, readRows, windowed]
  );
  const steppedRows = useMemo(
    () => (steppedIssues === undefined ? NO_ISSUES : listedDoneRows(steppedIssues, windowed)),
    [steppedIssues, windowed]
  );

  // The items: the close days of the listed done rows the board's map does not hold, from the
  // oldest such close to the newest on a page, and to the clock of the read the rows came from for
  // a read of every done row: the stepped-from read's while its answer stands in for the next.
  const rowsRead = doneHeld ? stepped : done;
  const itemsTo = rowsRead?.kind === "all" ? rowsRead.nowMs : undefined;
  const windows = useMemo(
    () =>
      !reads.legion || !listsDone || board.data === undefined
        ? []
        : itemsWindows(doneRows, board.data, itemsTo),
    [reads.legion, listsDone, board.data, doneRows, itemsTo]
  );
  const itemsRead = reads.legion && board.data !== undefined && windows.length > 0;
  // The items read of the stepped-from read's rows, by its key: the one items read whose answer
  // the items read of the next hour's rows keeps on screen, with those rows, until its own comes.
  // It is observed with no read of its own, so its answer stays at hand, and on screen, if the
  // next one fails. A step past UTC midnight moves a read of every done row's items on, as their
  // days run to its clock.
  const stepping = stepped !== undefined;
  const steppedTo = stepped?.kind === "all" ? stepped.nowMs : undefined;
  const steppedWindows = useMemo(
    () =>
      !reads.legion || !stepping || board.data === undefined
        ? []
        : itemsWindows(steppedRows, board.data, steppedTo),
    [reads.legion, stepping, board.data, steppedRows, steppedTo]
  );
  const steppedItemsRead = legionItemsQuery(project, steppedWindows);
  const steppedItems = useQuery({ ...steppedItemsRead, enabled: false });
  const steppedItemsKey =
    steppedWindows.length === 0 ? undefined : hashKey(steppedItemsRead.queryKey);
  const items = useQuery({
    ...legionItemsQuery(project, windows),
    placeholderData: (previous, previousQuery) =>
      previousQuery !== undefined && hashKey(previousQuery.queryKey) === steppedItemsKey
        ? previous
        : undefined,
    enabled: itemsRead,
  });
  // The next hour's done read has answered and the items read of its rows is out, or failed with
  // no answer of its own: the stepped-from read's rows stay on screen with the facts of their own
  // items read, as a failed read keeps the rows it had, until a read of the next hour's answers.
  const itemsFailed = items.isError && items.data === undefined;
  const itemsHeld =
    stepping &&
    !doneHeld &&
    itemsRead &&
    (items.isPlaceholderData || (itemsFailed && steppedItems.data !== undefined));
  const steppedFromShown = doneHeld || itemsHeld;
  const shownRows = itemsHeld ? steppedRows : doneRows;
  // The facts of the rows on screen: the stepped-from items read's where the next one failed.
  const itemsData = itemsHeld && itemsFailed ? steppedItems.data : items.data;
  const all = useMemo(() => {
    const open = openRows ?? NO_ISSUES;
    if (shownRows.length === 0) return open;
    const keys = new Set(open.map((issue) => issue.key));
    return [...open, ...shownRows.filter((issue) => !keys.has(issue.key))];
  }, [openRows, shownRows]);
  const listedItems = useMemo(() => {
    if (itemsData === undefined) return undefined;
    const listed = new Set(shownRows.map((issue) => issue.key));
    const kept = Object.entries(itemsData).filter(([key]) => listed.has(key));
    return kept.length === 0 ? NO_FACTS : Object.fromEntries(kept);
  }, [itemsData, shownRows]);
  // A read the view does not make is answered: only a read that is out, or failed, holds a done
  // row's facts back. A later failed read keeps the facts it had.
  let itemsStatus: ReadStatus = "success";
  if (itemsRead) {
    if (itemsData === undefined) itemsStatus = items.status;
  } else if (board.data === undefined && reads.legion && done !== undefined) {
    itemsStatus = board.status === "error" ? "error" : "pending";
  }
  const legionReads = useMemo<LegionReads | undefined>(
    () =>
      reads.legion
        ? { board: board.data, boardStatus: board.status, items: listedItems, itemsStatus }
        : undefined,
    [reads.legion, board.data, board.status, listedItems, itemsStatus]
  );
  useDoneFactsCurrent({
    board: board.data,
    doneAt: doneRead.dataUpdatedAt,
    doneKey: done === undefined ? "" : JSON.stringify(done),
    doneRows,
    items: itemsRead ? items : undefined,
  });

  // Each build is of its own moment (`Item.at`): the board's facts that grow are closed at it,
  // and the rows' times count to it. A board frame builds the rows again, and the board's header
  // moves with each read of the daemon, once a minute (`legionBoardView` in `api/live_frames.go`).
  const allItems = useBuiltItems(all, registry, viewer, legionReads);
  const listingError =
    done !== undefined && doneRead.isError
      ? doneRead
      : reads.open && openIssues.isError
        ? openIssues
        : undefined;
  return {
    allItems,
    board,
    /** The done rows on screen are the stepped-from read's answer, which stands in for the next
     *  hour's done read while that read is out or after it failed (`steppedFromShown`). */
    doneHeld,
    doneLoaded,
    doneRead,
    /** Every done issue the paged read's window holds, where the view reads a page: the
     *  stepped-from read's while its rows are on screen. */
    doneTotal: paged
      ? (itemsHeld || failedHeld ? steppedPage.data : donePage.data)?.total
      : undefined,
    issues: openIssues,
    items,
    itemsStatus,
    listingError,
    /** The done rows on screen, the page's `total` and the facts of those rows are still those
     *  of the read the hour's step moved on from (`steppedFrom`) and of its items read, whose
     *  clock the view's Closed window is read against until the next hour's done read and the
     *  items read of its rows have answered: through a failed read of either, whose error and
     *  Retry stand over those rows, too. */
    steppedFromShown,
  };
}

/**
 * The issues of a listing that advances a priority, as its table shows them: its open read, and
 * its whole listing once the reader lets `closed` issues through. Two reads, never three: the
 * open read stops once the whole one has answered, so a live event refetches one listing. A
 * listing its open read answers whole never asks for the whole one (`answeredWhole`, which its
 * table reads). A priority belongs to no project, so the listing is the work of every project.
 */
export function useAdvancesTableItems(
  listing: AdvancesListing,
  {
    closed,
    registry,
    viewer,
  }: { closed: boolean; registry: AgentRegistry; viewer?: string | undefined }
) {
  const whole = useQuery({ ...advancesIssuesQuery(listing), enabled: closed });
  const wholeIn = closed && whole.data !== undefined;
  const open = useQuery({ ...advancesIssuesQuery(listing, true), enabled: !wholeIn });
  // The whole listing once it has answered; else the open read.
  const issues = wholeIn ? whole : open;
  const all = issues.data ?? NO_ISSUES;
  const allItems = useBuiltItems(all, registry, viewer);
  const listingError = closed && whole.isError ? whole : open.isError ? open : undefined;
  return { allItems, issues, whole, wholeIn, listingError };
}

/**
 * The three rules that keep the facts of the done rows a view lists current (the spec's Loading
 * section). First, a live event reads the view's listing again, and its items are read again
 * with it. Second, a close whose items answer holds no row for the closed issue reads the items
 * once more 60 s later. Third, a board push that changes or removes the key of a listed done row
 * in the board's map reads the items again. `items` is the items read, where the view makes one.
 */
function useDoneFactsCurrent({
  board,
  doneAt,
  doneKey,
  doneRows,
  items,
}: {
  board: LegionBoardResponse | undefined;
  doneAt: number;
  doneKey: string;
  doneRows: readonly IssueSummary[];
  items:
    | {
        readonly data: Readonly<Record<string, LegionFacts>> | undefined;
        readonly dataUpdatedAt: number;
        readonly refetch: (options: { cancelRefetch: boolean }) => Promise<unknown>;
      }
    | undefined;
}) {
  // The latest of what the rules read, so each effect runs on its own trigger alone.
  const latest = useRef({ doneRows, items });
  latest.current = { doneRows, items };
  // A read that is out already answers for this one too.
  const readAgain = useCallback(
    () => void latest.current.items?.refetch({ cancelRefetch: false }),
    []
  );
  const seen = useRef<{ key: string; at: number; keys: ReadonlySet<string> } | undefined>(
    undefined
  );
  const closing = useRef<{ keys: readonly string[]; itemsAt: number } | undefined>(undefined);
  // The timers of the second rule that have not fired yet, cleared as the view goes.
  const [timers] = useState(() => new Set<ReturnType<typeof setTimeout>>());
  useEffect(
    () => () => {
      for (const timer of timers) clearTimeout(timer);
      timers.clear();
    },
    [timers]
  );

  // The first rule, and the close the second waits on: the same done read answered again.
  useEffect(() => {
    const keys = new Set(latest.current.doneRows.map((issue) => issue.key));
    const before = seen.current;
    seen.current = { key: doneKey, at: doneAt, keys };
    if (doneKey === "" || doneAt === 0) return;
    if (before === undefined || before.key !== doneKey || before.at === 0 || before.at === doneAt)
      return;
    const closed = [...keys].filter((key) => !before.keys.has(key));
    if (closed.length > 0)
      closing.current = { keys: closed, itemsAt: latest.current.items?.dataUpdatedAt ?? 0 };
    readAgain();
  }, [doneKey, doneAt, readAgain]);

  // The second rule: the items answer a close started, which holds no row for a closed issue.
  const itemsAt = items?.dataUpdatedAt ?? 0;
  useEffect(() => {
    const wait = closing.current;
    const answered = latest.current.items?.data;
    if (wait === undefined || answered === undefined || itemsAt === wait.itemsAt) return;
    closing.current = undefined;
    if (wait.keys.every((key) => Object.hasOwn(answered, key))) return;
    const timer = setTimeout(() => {
      timers.delete(timer);
      readAgain();
    }, CLOSE_ITEMS_AGAIN_MS);
    timers.add(timer);
  }, [itemsAt, readAgain, timers]);

  // The third rule: a board push that changes or removes a listed done row's key in its map.
  const boardIssues = board?.issues;
  const held = useRef(boardIssues);
  useEffect(() => {
    const before = held.current;
    held.current = boardIssues;
    if (before === undefined || before === null || before === boardIssues) return;
    const moved = latest.current.doneRows.some(
      ({ key }) => Object.hasOwn(before, key) && boardIssues?.[key] !== before[key]
    );
    if (moved) readAgain();
  }, [boardIssues, readAgain]);
}
