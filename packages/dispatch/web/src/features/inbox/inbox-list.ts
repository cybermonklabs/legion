/**
 * The Inbox's list as one rule over the two reads it is drawn from: the rows its address keeps,
 * narrowed, sorted and banded, and the row its reading column opens on those bands. The page
 * draws its list through these (`Inbox.tsx`), and the landing answers the row the Inbox opens by
 * the same rule (`inbox_pick.go` in `packages/envoy/internal/dispatch/api`), the two held to one
 * table of addresses and the rows they open (`inbox-open-row.test.ts`). Nothing here reads a
 * clock, a store or the page: the clock, the reader and the rows a live write keeps are the
 * caller's.
 */

import type { InboxRow } from "../../api/types";
import { INBOX_FILTER_FIELDS, type InboxRoute } from "../refs/page-routes";
import { waitingOnHuman } from "./BlockedOnYou";
import {
  ALL_GROUP_KEY,
  group,
  type InboxGroup,
  inFieldFilter,
  LATER_GROUP_KEY,
  sortRows,
} from "./grouping";
import { GROUP_PAGE } from "./InboxGroups";
import { inboxWords, matchesInboxSearch } from "./inbox-search";
import { type InboxListRow, rowId } from "./list-row";
import { columnDefaultRow } from "./pane-selection";
import { inAssigneeFilter, sectionTitles } from "./sections";

/** What the list is drawn from: the two reads the page holds. */
export interface InboxListReads {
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
function asksOfAgent(
  asks: readonly InboxRow[],
  agent: string | undefined
): readonly InboxRow[] {
  return agent === undefined ? asks : asks.filter((ask) => askedBy(ask, agent));
}

/**
 * Every row this list could hold before its five fields narrow it, which is what the bar counts:
 * the asks the address's agent and section keep, then the reader's threads. A list of asks alone
 * (`inboxAsksOnly`) holds no thread, and the Dismissed view is the other way round - an ask is
 * never dismissed, so it holds threads alone. `now` is the clock a snooze is judged against
 * under `?section=needs-you`.
 */
export function inboxCandidates(
  route: InboxRoute,
  reads: InboxListReads,
  now: number
): InboxListRow[] {
  const fromAgent = route.show === "dismissed" ? [] : asksOfAgent(reads.asks, route.agent);
  const kept = route.section === "needs-you" ? waitingOnHuman(fromAgent, now) : fromAgent;
  const askRows = kept.map((ask): InboxListRow => ({ ask, kind: "ask" }));
  return inboxAsksOnly(route) ? askRows : [...askRows, ...reads.threads];
}

/**
 * The rows the list shows, in the order it shows them. The assignee selection, the typed words
 * and the four field filters all decide what is listed, with one exception that outranks them
 * all: an ask `liveWrite` names, whose "Assign to me" or hand-on write is live, stays. Taking a
 * question under the Unassigned filter is exactly the first case - the row stops matching the
 * moment the optimistic assignment lands - and handing a question on in the reader's own list is
 * the second, since the optimistic `waiting_on_person` is read by this very filter. Unmounting
 * either control would take `Assigning…` or `Handing on…`, a refusal and its Retry off the
 * screen with it. A landing holds no such write.
 *
 * The Dismissed view keeps the server's own order, newest dismissal first; every other list is
 * in the order the address's sort names.
 */
export function inboxShown(
  candidates: readonly InboxListRow[],
  route: InboxRoute,
  viewer: string | undefined,
  liveWrite: (askId: string) => boolean
): InboxListRow[] {
  const selection = inboxSelection(route, viewer);
  const words = inboxWords(route);
  const filters = route.filters ?? {};
  const reader = viewer ?? "";
  const narrowed = candidates.filter(
    (row) =>
      (row.kind === "ask" && liveWrite(row.ask.id)) ||
      (inAssigneeFilter(row, selection, reader) &&
        matchesInboxSearch(row, words) &&
        INBOX_FILTER_FIELDS.every((field) => inFieldFilter(row, field, filters[field], reader)))
  );
  return route.show === "dismissed" ? narrowed : sortRows(narrowed, route.sort ?? "newest", reader);
}

/** The bands `shown` is drawn in, judged against the clock `now`: a snoozed row rejoins its band
 *  once its moment passes. The bands are headed for the list's own selection, so another
 *  person's question is not "Waiting on you". The Dismissed view bands nothing: it is one list of
 *  what the reader has already dealt with. */
export function inboxBands(
  shown: readonly InboxListRow[],
  route: InboxRoute,
  viewer: string,
  now: number
): InboxGroup[] {
  if (route.show === "dismissed") return [{ key: ALL_GROUP_KEY, label: undefined, rows: shown }];
  const titles = sectionTitles(inboxSelection(route, viewer), viewer);
  return group(shown, route.group ?? "priority", { now, titles, viewer });
}

/** What the page holds of the reader's hand over the bands. */
export interface InboxBandView {
  /** Whether the list is the Dismissed view, which pages at the server. */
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
  if (view.folded.has(key)) {
    return rows.filter((row) => row.kind === "ask" && view.snoozing.has(row.ask.id));
  }
  // The Dismissed view pages at the server: every row a page answered is drawn, and **Show
  // more** reads the next 200 rather than revealing rows already here.
  if (view.dismissed) return rows;
  return rows.slice(0, (view.pages.get(key) ?? 1) * GROUP_PAGE);
}

/** What a landing draws of every band: its first page, and no write out. */
const FIRST_PAGES: ReadonlyMap<string, number> = new Map();
const NO_WRITES: ReadonlySet<string> = new Set();

/**
 * The id of the row the reading column opens on `bands` as the page lands on them, or undefined
 * where it opens none: the row `item` names where the bands hold it, else the first row the
 * reader can see, the column's own rule (`columnDefaultRow`). `folded` is the reader's folds of
 * the grouping the address names. A landing draws each band's first page and holds no write.
 *
 * An `item` the bands hold out of the reader's sight is selected, and the page opens Later for it
 * (`openFoldedBand`, `usePaneSelection`): a row deferred into a folded Later is in sight then and
 * stays open. Any other such row - in a band the reader folded, or past its band's first page -
 * is still out of sight, so the column takes the first row the reader can see then, Later open.
 */
export function inboxOpenRow(
  bands: readonly InboxGroup[],
  {
    dismissed,
    folded,
    item,
  }: { dismissed: boolean; folded: ReadonlySet<string>; item: string | undefined }
): string | undefined {
  const listed = bands.flatMap((band) => band.rows.map((row) => ({ row })));
  const inSight = (shut: ReadonlySet<string>) =>
    bands.flatMap((band) =>
      drawnRows(band.key, band.rows, {
        dismissed,
        folded: shut,
        pages: FIRST_PAGES,
        snoozing: NO_WRITES,
      }).map((row) => ({ row }))
    );
  const visible = inSight(folded);
  const pick = columnDefaultRow(listed, visible, item, undefined);
  if (pick === undefined || visible.some(({ row }) => rowId(row) === pick)) return pick;
  const opened = new Set(folded);
  opened.delete(LATER_GROUP_KEY);
  const reopened = inSight(opened);
  return reopened.some(({ row }) => rowId(row) === pick)
    ? pick
    : columnDefaultRow(listed, reopened, item, item);
}
