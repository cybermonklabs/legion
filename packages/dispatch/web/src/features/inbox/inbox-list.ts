/**
 * The Inbox's list as one rule over the two reads it is drawn from: the rows its address keeps,
 * narrowed, sorted and banded, the rows of each band the page draws, and the row its reading
 * column opens on them. The page draws its list through these (`Inbox.tsx`) and its reading
 * column opens the row `inboxColumnPick` answers (`pane-selection.ts`), and the landing answers
 * the row the Inbox opens by the same rule (`inbox_pick.go` in
 * `packages/envoy/internal/dispatch/api`), the two held to one table of addresses and the rows
 * they open (`inbox-open-row.test.ts`). Nothing here reads a clock, a store or the page: the
 * clock and the reader are the caller's, and a row a write of the reader's keeps where they saw
 * it is the page's own (`heldRow` in `Inbox.tsx`), which no landing holds.
 */

import { INBOX_GROUP_PAGE } from "@legion/contracts/dispatch-api-constants";

import type { InboxRow } from "../../api/types";
import { INBOX_FILTER_FIELDS } from "../refs/page-routes";
import { waitingOnHuman } from "./BlockedOnYou";
import { inAnsweredByFilter } from "./done";
import { ALL_GROUP_KEY, group, type InboxGroup, inFieldFilter, sortRows } from "./grouping";
import type { InboxRoute } from "./inbox-route";
import { inboxWords, matchesInboxSearch } from "./inbox-search";
import { type InboxListRow, rowId } from "./list-row";
import { inAssigneeFilter, sectionTitles } from "./sections";

/** What the list is drawn from: the two reads the page holds. */
interface InboxListReads {
  /** The open asks of the shell's inbox read (`GET /api/v1/inbox`). */
  readonly asks: readonly InboxRow[];
  /** The reader's threads of the list the address shows (`useInboxThreadRows`): their Inbox, or
   *  under `?show=dismissed` what they dismissed out of it, in the server's order. */
  readonly threads: readonly InboxListRow[];
}

/** Whether the address narrows the list to asks. An agent filter and `?section=needs-you` both
 *  do, so neither lists a thread: one is about what an agent asked, the other about what waits
 *  on the reader now. */
export function inboxAsksOnly(route: InboxRoute): boolean {
  return route.agent !== undefined || route.section === "needs-you";
}

/** Who the list is for: what `?assignee=` carries, and the reader alone when it carries nothing.
 *  The address is the whole memory - a filter the reader can link, and nothing kept behind their
 *  back. Nobody is the reader until the sign-in read names them. */
export function inboxSelection(route: InboxRoute, viewer: string | undefined): readonly string[] {
  return route.assignees ?? (viewer === undefined ? [] : [viewer]);
}

/** Whether the session `agent` asked `ask`. */
export function askedBy(ask: InboxRow, agent: string): boolean {
  return ask.author.kind === "session" && ask.author.id === agent;
}

/** The asks the session `agent` asked, or every ask where the address names no agent. */
function asksOfAgent(asks: readonly InboxRow[], agent: string | undefined): readonly InboxRow[] {
  return agent === undefined ? asks : asks.filter((ask) => askedBy(ask, agent));
}

/**
 * Every row this list could hold before its five fields narrow it, which is what the bar counts:
 * the asks the address's agent and section keep, then the reader's threads. A list of asks alone
 * (`inboxAsksOnly`) holds no thread, and Done is the other way round - an ask is
 * never dismissed, so it holds threads alone. `now` is the clock a snooze is judged against
 * under `?section=needs-you`.
 */
export function inboxCandidates(
  route: InboxRoute,
  reads: InboxListReads,
  now: number
): InboxListRow[] {
  const fromAgent = route.show === "done" ? [] : asksOfAgent(reads.asks, route.agent);
  const kept = route.section === "needs-you" ? waitingOnHuman(fromAgent, now) : fromAgent;
  const askRows = kept.map((ask): InboxListRow => ({ ask, kind: "ask" }));
  return inboxAsksOnly(route) ? askRows : [...askRows, ...reads.threads];
}

/**
 * The rows the list shows, in the order it shows them. The assignee selection, the typed words
 * and the four field filters all decide what is listed. A row a write of the reader's takes out
 * of them while it is out is not listed here: the page keeps it where the reader saw it
 * (`heldRow` in `Inbox.tsx`), and a landing holds no such write.
 *
 * Done keeps its own order, newest handled first (`doneRows`), and narrows by its **Answered by**
 * as well (`inAnsweredByFilter`); every other list is
 * in the order the address's sort names.
 */
export function inboxShown(
  candidates: readonly InboxListRow[],
  route: InboxRoute,
  viewer: string | undefined
): InboxListRow[] {
  const selection = inboxSelection(route, viewer);
  const words = inboxWords(route);
  const filters = route.filters ?? {};
  const reader = viewer ?? "";
  // Done's **Answered by**, and nothing outside Done.
  const answeredBy = route.show === "done" ? (route.answeredBy ?? []) : [];
  const narrowed = candidates.filter(
    (row) =>
      inAssigneeFilter(row, selection, reader) &&
      matchesInboxSearch(row, words) &&
      INBOX_FILTER_FIELDS.every((field) => inFieldFilter(row, field, filters[field], reader)) &&
      inAnsweredByFilter(row, answeredBy)
  );
  return route.show === "done" ? narrowed : sortRows(narrowed, route.sort ?? "newest", reader);
}

/** The bands `shown` is drawn in, judged against the clock `now`: a snoozed row rejoins its band
 *  once its moment passes. The bands are headed for the list's own selection, so another
 *  person's question is not "Waiting on you". Done bands nothing: it is one list of
 *  what the reader has already dealt with. */
export function inboxBands(
  shown: readonly InboxListRow[],
  route: InboxRoute,
  viewer: string,
  now: number
): InboxGroup[] {
  if (route.show === "done") return [{ key: ALL_GROUP_KEY, label: undefined, rows: shown }];
  const titles = sectionTitles(inboxSelection(route, viewer), viewer);
  return group(shown, route.group ?? "priority", { now, titles, viewer });
}

/** What the page holds of the reader's hand over the bands. */
export interface InboxBandView {
  /** Whether the list is Done, which pages at the server. */
  readonly dismissed: boolean;
  /** The bands the reader folded shut, of the grouping the address names. */
  readonly folded: ReadonlySet<string>;
  /** How many pages each band is drawing, by band key; a band absent here draws its first. */
  readonly pages: ReadonlyMap<string, number>;
  /** Ask ids whose own snooze write is out. */
  readonly snoozing: ReadonlySet<string>;
}

/**
 * The rows of one band the page draws. A row in a band the reader has not opened is not on the
 * page: the band renders its heading and count and none of its rows, so there is no checkbox to
 * untick, and the reader may well have set that row's own moment since marking it - a pick that
 * wrote it would overwrite what they chose. A row whose own snooze write is still in flight stays
 * rendered inside the fold, so it still counts. One rule, read by the selection and by the
 * render.
 */
export function drawnRows(
  key: string,
  rows: readonly InboxListRow[],
  view: InboxBandView
): readonly InboxListRow[] {
  // Selection includes every loaded Done row, including those outside its drawn window.
  if (view.dismissed) return rows;
  if (view.folded.has(key)) {
    return rows.filter((row) => row.kind === "ask" && view.snoozing.has(row.ask.id));
  }
  return rows.slice(0, (view.pages.get(key) ?? 1) * INBOX_GROUP_PAGE);
}

/** A row of the list under the band it is drawn in. */
interface BandedRow {
  /** The key of the band the row is drawn under. */
  readonly group: string;
  readonly row: InboxListRow;
}

/** The reading column's pick on the list (`inboxColumnPick`), each row by its `rowId`. */
export interface InboxColumnPick {
  /** The row the address names, where the list holds it and has not answered that address. */
  readonly addressed: string | undefined;
  /** The band opened for `addressed` where the reader cannot see that row: the band holding it. */
  readonly opens: string | undefined;
  /** The row the column shows: `addressed` where the reader can see it once `opens` is open,
   *  else the first row they can see then, else none. */
  readonly row: string | undefined;
}

/**
 * The row the Inbox's reading column opens on the list, and the band it opens on the way: the
 * page's own pick (`usePaneSelection`), which the landing's pick (`inboxColumnPick` in
 * `inbox_pick.go`) is held to by one table (`inbox-open-row.test.ts`). `listed` is every row the
 * bands hold, a folded band's included, each under its band and in the list's order; `view` the
 * reader's hand over the bands, which says the rows they can see (`drawnRows`); `item` the
 * address's `?item=`, and `answered` the `?item=` the list answered last, which names no row
 * again. A row the address names out of the reader's sight has the band that holds it opened for
 * this view - a link is what they asked to read - and is shown where they can see it then; any
 * other address shows the first row they can see.
 */
export function inboxColumnPick(
  listed: readonly BandedRow[],
  view: InboxBandView,
  item: string | undefined,
  answered: string | undefined
): InboxColumnPick {
  const addressed =
    item === answered ? undefined : listed.find((placed) => rowId(placed.row) === item);
  if (addressed === undefined) {
    return { addressed: undefined, opens: undefined, row: inSight(listed, view)[0] };
  }
  const id = rowId(addressed.row);
  if (inSight(listed, view).includes(id)) return { addressed: id, opens: undefined, row: id };
  const opens = addressed.group;
  const folded = new Set(view.folded);
  folded.delete(opens);
  const then = inSight(listed, { ...view, folded });
  return { addressed: id, opens, row: then.includes(id) ? id : then[0] };
}

/** The rows of `listed` the reader can see under `view`, by their `rowId`, in the order they see
 *  them: what each band draws (`drawnRows`). */
function inSight(listed: readonly BandedRow[], view: InboxBandView): string[] {
  const bands = new Map<string, InboxListRow[]>();
  for (const { group, row } of listed) {
    const rows = bands.get(group);
    if (rows === undefined) bands.set(group, [row]);
    else rows.push(row);
  }
  return [...bands].flatMap(([key, rows]) => drawnRows(key, rows, view).map((row) => rowId(row)));
}
