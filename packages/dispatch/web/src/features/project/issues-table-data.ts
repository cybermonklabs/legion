import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  issueListingQuery,
  legionBoardQuery,
  legionItemsQuery,
  listingFirstPageQuery,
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

/**
 * Whether a table draws its listing's first page while the listing's whole read is out
 * (`useListingRead`), rather than waiting for the whole read alone:
 * - the work under one priority, a listing that names no statuses: it grows with the priority,
 *   and its whole read answers too late for the page's first rows;
 * - the work in flight under no priority, the priorities page's first fault list, whose whole read
 *   is over the same bound.
 *
 * A project's listing is read whole alone, and so is the second fault list, the priority work
 * parked in backlog or icebox, whose whole read answers within the bound.
 */
export function readsInPages(listing: IssueListing): listing is AdvancesListing {
  return "advances" in listing && (listing.statuses === undefined || listing.advances === "none");
}

/** What a table reads of its listing (`useListingRead`). */
export interface ListingRead {
  /** The rows read so far, in the order the server answers them, or undefined before the first
   *  answer: the whole read's, else the first page's. */
  readonly data: readonly IssueSummary[] | undefined;
  /** When the read supplying `data` last answered successfully, even with unchanged rows;
   *  zero before its first answer. */
  readonly dataUpdatedAt: number;
  /** Whether the whole listing is in: the whole read answered. While a table read in pages
   *  draws its first page alone, this is false. */
  readonly allIn: boolean;
  /** How many rows the listing holds: the rows of the whole read, else the count the first page
   *  carries. Undefined before the first answer. */
  readonly total: number | undefined;
  readonly isPending: boolean;
  /** Whether the whole read failed, once the client's own retries of it (`queryRetry`) are spent. */
  readonly isError: boolean;
  /** Reads the listing again: the whole read. */
  readonly refetch: () => Promise<unknown>;
}

/**
 * One read of a table's listing, its open issues alone (`open`) or every issue. It reads the
 * listing whole (`issueListingQuery`). A listing read in pages (`readsInPages`) also reads its
 * first page (`listingFirstPageQuery`), but only while the whole read has not answered: the table
 * draws the first page as soon as it answers, in the server's order (lifecycle status, then rank),
 * and swaps to the whole list when the whole read answers. Until then `allIn` is false, and what
 * waits for it is `AllInContext`'s rule. Once the whole read holds the listing, nothing reads the
 * first page again: a refresh reads the whole read alone.
 *
 * The priority page's table and its links out of the scope both take this read of the work under
 * the priority, so the two share one set of requests. The priorities page's table of the work in
 * flight under no priority reads its listing the same way. `enabled` false holds both reads.
 */
export function useListingRead(listing: IssueListing, open: boolean, enabled = true): ListingRead {
  const whole = useQuery({ ...issueListingQuery(listing, open), enabled });
  const first = useInfiniteQuery({
    ...listingFirstPageQuery(listing, open),
    enabled: enabled && readsInPages(listing) && whole.data === undefined,
  });
  const page = first.data?.pages[0];
  const rows = whole.data ?? page?.issues ?? undefined;
  return {
    data: rows,
    dataUpdatedAt: whole.data !== undefined ? whole.dataUpdatedAt : first.dataUpdatedAt,
    allIn: whole.data !== undefined,
    total: whole.data?.length ?? page?.total,
    isPending: rows === undefined && !whole.isError,
    isError: whole.isError,
    refetch: () => whole.refetch(),
  };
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
 *  daemon. A listing's `nowMs` holds its answer clock through builds caused by registry changes. */
function useBuiltItems(
  all: readonly IssueSummary[],
  registry: AgentRegistry,
  viewer: string | undefined,
  legion?: LegionReads,
  nowMs?: number
) {
  const text = useAgentText();
  return useMemo(
    () =>
      buildItems(
        all,
        text.label,
        (issue) => issue.claim === null || claimIsTakeable(issue.claim, registry),
        { legion, viewer, nowMs }
      ),
    [all, text, registry, legion, viewer, nowMs]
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
 * (`steppedFrom`, `doneHeld`).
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
  // Disabled observers keep the last answered window available independently of the active
  // observers' history, which can include a newer listing whose items have never answered.
  const steppedPageRead = projectDonePageQuery(project, {
    offset: stepped?.kind === "page" ? stepped.offset : 0,
    size: stepped?.kind === "page" ? stepped.size : 0,
    window: stepped?.window,
  });
  const steppedEveryRead = projectDoneIssuesQuery(project, stepped?.window);
  const steppedPage = useQuery({ ...steppedPageRead, enabled: false });
  const steppedEvery = useQuery({ ...steppedEveryRead, enabled: false });
  const steppedData =
    stepped === undefined
      ? undefined
      : stepped.kind === "page"
        ? steppedPage.data
        : steppedEvery.data;
  const everyDone = useQuery({
    ...projectDoneIssuesQuery(project, done?.window),
    enabled: done?.kind === "all",
  });
  const pageRead = projectDonePageQuery(project, {
    offset: done?.kind === "page" ? done.offset : 0,
    size: done?.kind === "page" ? done.size : 0,
    window: done?.window,
  });
  const donePage = useQuery({
    ...pageRead,
    // Only a pager step within the same window keeps a placeholder. An hourly step takes both
    // its rows and their facts from the disabled observers until the new reads have answered.
    placeholderData: (previous, previousQuery) =>
      previousQuery !== undefined &&
      sameDoneWindow(previousQuery.queryKey, pageRead.queryKey)
        ? previous
        : undefined,
    enabled: paged,
  });
  const doneRead = paged ? donePage : everyDone;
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
  const readRows = paged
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

  // A read of every done row runs its items to its own clock; a page reads their close days.
  const itemsTo = done?.kind === "all" ? done.nowMs : undefined;
  const windows = useMemo(
    () =>
      !reads.legion || !listsDone || board.data === undefined
        ? []
        : itemsWindows(doneRows, board.data, itemsTo),
    [reads.legion, listsDone, board.data, doneRows, itemsTo]
  );
  const itemsRead = reads.legion && board.data !== undefined && windows.length > 0;
  // The held listing and its items are observed together, including across UTC midnight,
  // when a read of every done row's items moves on to a new set of days.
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
  const items = useQuery({
    ...legionItemsQuery(project, windows),
    enabled: itemsRead,
  });
  // A later failed read with data keeps the answer it had. A first read without an answer
  // keeps the entire stepped-from answer, not the new listing with the old listing's facts.
  let itemsStatus: ReadStatus = "success";
  if (itemsRead) {
    if (items.data === undefined) itemsStatus = items.status;
  } else if (board.data === undefined && reads.legion && done !== undefined) {
    itemsStatus = board.status === "error" ? "error" : "pending";
  }
  const shown =
    stepped !== undefined &&
    steppedData !== undefined &&
    (doneRead.data === undefined || doneRead.isPlaceholderData || itemsStatus !== "success") &&
    (!reads.legion ||
      (board.data !== undefined &&
        (steppedWindows.length === 0 || steppedItems.data !== undefined)))
      ? {
          held: true,
          rows: steppedRows,
          facts: steppedItems.data,
          total: stepped.kind === "page" ? steppedPage.data?.total : undefined,
          itemsStatus: "success" as const,
        }
      : {
          held: false,
          rows: doneRows,
          facts: items.data,
          total: paged ? donePage.data?.total : undefined,
          itemsStatus,
        };
  const { rows: shownRows, facts: itemsData } = shown;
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
  const legionReads = useMemo<LegionReads | undefined>(
    () =>
      reads.legion
        ? {
            board: board.data,
            boardStatus: board.status,
            items: listedItems,
            itemsStatus: shown.itemsStatus,
          }
        : undefined,
    [reads.legion, board.data, board.status, listedItems, shown.itemsStatus]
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
    /** The whole stepped-from answer stays on screen until the next listing and items answer. */
    doneHeld: shown.held,
    doneLoaded: done !== undefined && (doneRead.data !== undefined || shown.held),
    doneRead,
    /** Every done issue the paged read's window holds, from the answer on screen. */
    doneTotal: shown.total,
    issues: openIssues,
    items,
    itemsStatus: shown.itemsStatus,
    listingError,
  };
}

/**
 * The issues of a listing that advances a priority, as its table shows them: its open read, and
 * its whole listing once the reader lets `closed` issues through. A large listing starts its
 * first page beside each whole read (`useListingRead`), so its first rows need not wait for all
 * of them. Once the read including closed rows has an answer, the open read stops, so a live
 * event refreshes one listing. A listing its open read answers whole never asks for the other
 * one (`answeredWhole`). A priority belongs to no project, so this is every project's work.
 */
export function useAdvancesTableItems(
  listing: AdvancesListing,
  {
    closed,
    registry,
    viewer,
  }: { closed: boolean; registry: AgentRegistry; viewer?: string | undefined }
) {
  const whole = useListingRead(listing, false, closed);
  const wholeIn = closed && whole.data !== undefined;
  const open = useListingRead(listing, true, !wholeIn);
  // The whole listing once it has answered; else the open read.
  const issues = wholeIn ? whole : open;
  const all = issues.data ?? NO_ISSUES;
  const allItems = useBuiltItems(all, registry, viewer, undefined, issues.dataUpdatedAt);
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
