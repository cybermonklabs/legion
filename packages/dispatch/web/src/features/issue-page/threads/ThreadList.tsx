import {
  type InfiniteData,
  type UseInfiniteQueryResult,
  useInfiniteQuery,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { userStateQuery, whoAmIQuery } from "../../../api/queries";
import type { Actor, IssueDetails, MyRepliesResponse, MyReplyRow } from "../../../api/types";
import { Pager } from "../../../components/Pager";
import { pagePaperBg } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import { dashboardRepliesQuery, isDaemon } from "../../dashboard/useWaitingItems";
import {
  moveTheBox,
  nearestScroll,
  placingPort,
  putTheBoxAt,
  whereTheReaderIs,
} from "../../doc/readers-place";
import { authorText, pageChrome } from "../../issue/text-marks";
import { buildIssuePath, type ThreadChoice, type ThreadsRoute } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-target";
import { holdPageScroll, type PageScrollHold } from "../identity-block";
import { useOneLineBox } from "../one-line";
import { ANSWER_LINES, EMPTY_STATE_LINES, THREADS_ANSWERS, THREADS_WORDS } from "../page-words";
import { FailedReadLine } from "../slots/failed-read-line";
import { askPageQuery, commentPageQuery, messagePageQuery, type RecordPage } from "./record-reads";
import { type ListChange, ThreadsBar } from "./ThreadChoices";
import { ThreadRow } from "./ThreadRow";
import { filterCount, type ListView, narrows } from "./thread-address";
import { THREADS_CONTROL, THREADS_CONTROL_START } from "./thread-controls";
import { type MarkReads, recordMark } from "./thread-marks";
import { type MergedRows, mergeThreads, type ThreadPage } from "./thread-merge";
import {
  isOlderBuild,
  pageNarrowing,
  type RoutePlan,
  type RouteReads,
  routePagesQuery,
  routePlans,
  THREADS_PAGE,
  threadEventsQuery,
} from "./thread-reads";
import { type ThreadRecord, threadRecords } from "./thread-records";

/**
 * The rows of Waiting on me (dispatch://INFRA-5704/spec#b-r-waiting, R6): every row of the
 * reader's unread `me/replies` of the issue, less each row whose root the Legion daemon of the
 * issue's project wrote (`isDaemon`, Dashboard's own rule), in that route's order, the newest reply
 * first. Undefined while that read has not answered. The Threads control counts these rows (R1),
 * never the read's `total`, so the count and the choice read one rule.
 */
function waitingRows(
  replies: Pick<MyRepliesResponse, "rows"> | undefined,
  project: string
): readonly MyReplyRow[] | undefined {
  return replies === undefined
    ? undefined
    : (replies.rows ?? []).filter((row) => !isDaemon(row.root_author, project));
}

/**
 * The number of the rows of Waiting on me over the read that Dashboard's threads and the header's
 * count send (`dashboardRepliesQuery`, with no `limit`), so the page sends it once for all three
 * (R1, R6, R15). The view row reads it for the Threads control (`slots/view-row.tsx`), and selects
 * the count alone so a change of rows with the same count does not re-render the row.
 */
export function useWaitingCount(issueKey: string, project: string): number | undefined {
  return useQuery({
    ...dashboardRepliesQuery(issueKey),
    ...EVENT_FRESH,
    select: (replies) => waitingRows(replies, project)?.length,
  }).data;
}

/** One read that failed, which the list says in its own words with the page's failed-read line
 *  and its Retry (`FailedReadLine`, content ST-7). */
interface FailedRead {
  /** Which read it is, which keys its line. */
  readonly id: string;
  /** What the line says the read could not do. */
  readonly message: string;
  /** The read's own count of failures, which keys the line's alert. */
  readonly failure: number;
  /** Asks that read alone again. */
  readonly retry: () => void;
  readonly retrying: boolean;
}

/** A build from before the thread pages answered a route's bare list (`isOlderBuild`), which is
 *  not read again by itself: its line's Retry reads it again (content ST-8). */
interface OlderBuild {
  readonly retry: () => void;
  readonly retrying: boolean;
}

/** What the list draws for the choice that is on, under the list's view. */
export interface ChoiceView {
  /** The rows of the page shown, in the list's order, or undefined while the choice draws none
   *  yet: a read its rows come from is out or failed. */
  readonly rows: readonly ThreadRecord[] | undefined;
  /** The page shown, from 1, and how many there are (content PG-2). */
  readonly page: number;
  readonly pages: number;
  /** Every row the choice holds under the view: the `Pager`'s count. */
  readonly count: number;
  /** Whether the page a step asked for waits on a read: the page before it stays drawn. */
  readonly busy: boolean;
  /** Whether that wait has stopped short of the page: a read the page waits on failed, or
   *  answered an older build, and only its line's Retry sends it again. The page before stays. */
  readonly stopped: boolean;
  /** The reads that failed, each its own line over the rows. */
  readonly failed: readonly FailedRead[];
  readonly olderBuild: OlderBuild | undefined;
}

/** One route's pages as a choice reads them, from its infinite query. */
interface RouteRead {
  readonly id: string;
  /** The pages read so far, first to last, or undefined while the first has not answered. */
  readonly pages: readonly ThreadPage[] | undefined;
  /** The read's error, null while none stands. */
  readonly error: unknown;
  readonly failure: number;
  readonly fetching: boolean;
  /** Whether the last page read names a next one (`before`). */
  readonly hasNext: boolean;
  /** Whether the read of the next page failed. */
  readonly nextFailed: boolean;
  /** Whether a read of the pages again failed, a refresh's after a write (R14): the pages it
   *  would have replaced stay drawn. */
  readonly refetchFailed: boolean;
  /** Reads the next page, or joins the read of it that is out. */
  readonly next: () => void;
  /** Reads the route again from its first page. */
  readonly refetch: () => void;
}

function routeRead(
  id: string,
  query: UseInfiniteQueryResult<InfiniteData<ThreadPage, unknown>, unknown>
): RouteRead {
  return {
    error: query.error,
    failure: query.errorUpdateCount,
    fetching: query.isFetching,
    hasNext: query.hasNextPage,
    id,
    // A press that finds the next page out joins that read rather than sending a second one.
    next: () => void query.fetchNextPage({ cancelRefetch: false }),
    nextFailed: query.isFetchNextPageError,
    pages: query.data?.pages,
    refetch: () => void query.refetch(),
    refetchFailed: query.isRefetchError,
  };
}

/** The id of the line of a choice's own page reads (`failedRoutes`): a step whose wait stopped
 *  waits on one of them, so the line's Retry takes that step up again (`ThreadList`). */
const PAGE_READS_LINE = "page";

/** One refusal for the list page, even when several of its routes fail (content ST-7, ST-15).
 *  Retry asks each failed first page or refresh from its start, and each failed next page from
 *  that position. Login, replies and mark failures keep their own distinct lines. */
function failedRoutes(routes: readonly RouteRead[], searching: boolean): FailedRead[] {
  const failed = routes.filter(
    (route) =>
      route.error !== null &&
      !isOlderBuild(route.error) &&
      (route.pages === undefined || route.refetchFailed || route.nextFailed)
  );
  if (failed.length === 0) return [];
  return [
    {
      failure: failed.reduce((sum, route) => sum + route.failure, 0),
      id: PAGE_READS_LINE,
      message: searching ? ANSWER_LINES.threads_search_unreadable : ANSWER_LINES.threads_unreadable,
      retry: () => {
        for (const route of failed) {
          if (route.pages === undefined || route.refetchFailed) route.refetch();
          else route.next();
        }
      },
      retrying: failed.some((route) => route.fetching),
    },
  ];
}

/** The older build's line of `routes`, whose Retry reads each route it answered again. */
function olderBuildOf(routes: readonly RouteRead[]): OlderBuild | undefined {
  const older = routes.filter((route) => isOlderBuild(route.error));
  if (older.length === 0) return undefined;
  return {
    retry: () => {
      for (const route of older) route.refetch();
    },
    retrying: older.some((route) => route.fetching),
  };
}

/** The route no slot reads (`useRouteReads`): its key stands for a slot that is off. */
const NO_PLAN: RoutePlan = { route: "comments" };

/**
 * The pages of the routes `plans` names (`routePlans`, at most three), each read through a slot of
 * its own, so the hooks stay the same in number whatever the filters pick. A slot no plan fills is
 * off and is no route of the choice. `on` sends the reads; while it is off a slot still answers
 * what the page holds of it.
 */
function useRouteReads(
  id: string,
  key: string,
  plans: readonly RoutePlan[],
  reads: RouteReads,
  on: boolean
): readonly RouteRead[] {
  const first = useInfiniteQuery({
    ...routePagesQuery(key, plans[0] ?? NO_PLAN, reads),
    enabled: on && plans[0] !== undefined,
  });
  const second = useInfiniteQuery({
    ...routePagesQuery(key, plans[1] ?? NO_PLAN, reads),
    enabled: on && plans[1] !== undefined,
  });
  const third = useInfiniteQuery({
    ...routePagesQuery(key, plans[2] ?? NO_PLAN, reads),
    enabled: on && plans[2] !== undefined,
  });
  return [first, second, third].flatMap((query, at) =>
    plans[at] === undefined ? [] : [routeRead(`${id}-${plans[at]?.route ?? ""}-${at}`, query)]
  );
}

/** What one choice draws under the list's view (`ChoiceView`), before the page's own reads. */
interface ChoicePages {
  readonly rows: readonly ThreadRecord[] | undefined;
  /** The page `rows` is: the page asked for, or the one before it while that page reads. */
  readonly shown: number;
  readonly count: number;
  readonly busy: boolean;
  readonly stopped: boolean;
  readonly failed: readonly FailedRead[];
  readonly olderBuild: OlderBuild | undefined;
  /** The records the choice read besides its pages: Waiting on me's thread reads. */
  readonly read: readonly ThreadRecord[];
}

/**
 * A choice that merges routes - All and Mine over the three routes, Agents over its one
 * (R3 to R5) - by `mergeThreads`, in pages of 20 (content PG-1 to PG-5). Once the reader asks for
 * a page past the pages read, the view reads the next page of each route the merge names
 * (`refill`), and the page before stays drawn, busy, until those reads answer, so each page is
 * drawn whole and replaces the one before it. A read that is out, or whose next page failed, is
 * not sent again here: its line's Retry sends it.
 */
function useMergedChoice({
  mine,
  on,
  order,
  page,
  ready = true,
  routes,
  searching,
  sort,
}: {
  /** The reader's login, for Mine (R4). */
  readonly mine?: string;
  /** Whether the choice is the one the list draws: only then is what this answers read, and only
   *  then are its pages merged. */
  readonly on: boolean;
  readonly order: ListView["order"];
  readonly page: number;
  /** Whether what its pages wait on has answered: Mine's, the reader's login. Until then the
   *  choice draws no row and reads no page further, though it is the one drawn. */
  readonly ready?: boolean;
  /** At most three, one for each slot of `useRouteReads`. */
  readonly routes: readonly RouteRead[];
  readonly searching: boolean;
  readonly sort: ListView["sort"];
}): ChoicePages {
  const live = on && ready;
  // Each route's pages are the query cache's answers, which it never changes in place, so the
  // same pages merge into the same rows and the merge runs again only once one of them changes.
  const [first, second, third] = routes.map((route) => route.pages);
  const count = routes.length;
  const merged = useMemo(
    () =>
      on
        ? mergeThreads({
            mine,
            order,
            routes: [first, second, third].slice(0, count).map((pages) => pages ?? []),
            shown: page * THREADS_PAGE,
            sort,
          })
        : NO_MERGE,
    [count, first, mine, on, order, page, second, sort, third]
  );
  useEffect(() => {
    if (!live) return;
    for (const at of merged.refill) {
      const route = routes[at];
      if (route?.hasNext === true && !route.fetching && !route.nextFailed) route.next();
    }
  });
  const drawn = live && routes.every((route) => route.pages !== undefined);
  const busy = merged.refill.length > 0;
  const shown = busy ? page - 1 : page;
  // The next pages the merge names (`refill`) are the reads the page asked for waits on, and one
  // that failed is not sent again here; another route's failure is not that page's.
  const stopped =
    busy &&
    merged.refill.some((at) => {
      const route = routes[at];
      return route?.nextFailed === true && !route.fetching;
    });
  return {
    busy: live && busy,
    count: drawn ? merged.count : 0,
    failed: live ? failedRoutes(routes, searching) : [],
    olderBuild: live ? olderBuildOf(routes) : undefined,
    read: [],
    rows: drawn ? merged.rows.slice((shown - 1) * THREADS_PAGE) : undefined,
    shown,
    stopped: live && stopped,
  };
}

/** What a choice the list does not draw merges: nothing, since nothing reads it. */
const NO_MERGE: MergedRows = { count: 0, left: 0, refill: [], rows: [] };

/** The records of each thread the pages hold, by the thread's id, the first route's first: the
 *  pages of each route in turn, `undefined` while its first page has not answered. */
function heldThreads(
  routes: readonly (readonly ThreadPage[] | undefined)[]
): ReadonlyMap<string, readonly ThreadRecord[]> {
  const held = new Map<string, readonly ThreadRecord[]>();
  for (const pages of routes) {
    for (const page of pages ?? []) {
      for (const source of page.threads ?? []) {
        const records = threadRecords(source);
        const thread = records[0]?.thread;
        if (thread !== undefined && !held.has(thread)) held.set(thread, records);
      }
    }
  }
  return held;
}

/** `heldThreads` of `routes`, at most three, one for each slot of `useRouteReads`, worked out
 *  again only once a route's pages are another answer: the query cache never changes an answer
 *  in place, so the same pages hold the same records. */
function useHeldThreads(
  routes: readonly RouteRead[]
): ReadonlyMap<string, readonly ThreadRecord[]> {
  const [first, second, third] = routes.map((route) => route.pages);
  const count = routes.length;
  return useMemo(
    () => heldThreads([first, second, third].slice(0, count)),
    [count, first, second, third]
  );
}

/** A page of Waiting on me as it was drawn whole. */
interface DrawnPage {
  readonly page: number;
  readonly rows: readonly ThreadRecord[];
}

/** A Waiting row requires complete participation even when its bodies are windowed. `null`
 *  identifies an older build without projecting partial authors. This capability check must not
 *  throw from select: QueryObserver renews a select error's timestamp on every result, causing
 *  useQueries' observer updates to notify again even when the cached answer has not changed. */
function waitingRecords(source: RecordPage): readonly ThreadRecord[] | null {
  if (
    !Array.isArray(source.authors) ||
    source.authors.length === 0 ||
    source.replies_remaining === undefined ||
    !Array.isArray(source.thread_writers)
  ) {
    return null;
  }
  return threadRecords(source);
}

/**
 * Waiting on me under the list's own view (R6): `rows`, 20 of them a page, which the `Pager`
 * pages in the browser (content section 7), each drawn from its thread, with the records of one
 * thread together at its row's place. A row whose thread a page of All or Mine holds (`held`) is
 * drawn from it. Every other row of the page asked for reads its five newest reply bodies through
 * the existing record query builders: at most 20 such reads per page, none for any other page,
 * and none before All's first pages have settled, which may hold it.
 *
 * A page waiting on such a read draws none of its rows: the page drawn last stays, busy, until the
 * page asked for is whole. So a step to the next page replaces one whole page with another, and a
 * refresh after a write that puts a thread no page holds among the rows (R14) keeps the page as it
 * was drawn until that thread's read answers, so no row drawn goes while a later read answers.
 */
function useWaitingChoice({
  held,
  heldSettled,
  issueKey,
  on,
  page,
  rows,
}: {
  readonly held: ReadonlyMap<string, readonly ThreadRecord[]>;
  /** Whether each of All's first pages has answered or failed. */
  readonly heldSettled: boolean;
  readonly issueKey: string;
  readonly on: boolean;
  readonly page: number;
  readonly rows: readonly MyReplyRow[] | undefined;
}): ChoicePages {
  const start = (page - 1) * THREADS_PAGE;
  const asked = (rows ?? []).slice(start, start + THREADS_PAGE);
  const unheld = on ? asked.filter((row) => !held.has(row.thread_id)) : [];
  const reads = useQueries({
    queries: unheld.map((row) => {
      const read =
        row.kind === "ask"
          ? askPageQuery(row.thread_id, 5)
          : row.kind === "message"
            ? messagePageQuery(issueKey, row.thread_id, 5)
            : commentPageQuery(row.thread_id, 5);
      return {
        ...read,
        ...EVENT_FRESH,
        enabled: heldSettled,
        select: waitingRecords,
      };
    }),
  });
  // Cached answers can keep a complete page drawn, but a failed refresh still draws Retry.
  // A failed read without an answer never supplies an empty row.
  const fetched = new Map<string, readonly ThreadRecord[]>();
  const failed: FailedRead[] = [];
  const older = reads.filter(
    (read) => isOlderBuild(read.error) || (!read.isError && read.data === null)
  );
  for (const [at, row] of unheld.entries()) {
    const read = reads[at];
    if (read?.data !== undefined && read.data !== null) {
      fetched.set(row.thread_id, read.data);
    }
    if (read?.isError === true && !isOlderBuild(read.error)) {
      failed.push({
        failure: read.errorUpdateCount,
        id: `thread-${row.thread_id}`,
        message: ANSWER_LINES.threads_record_unreadable,
        retry: () => void read.refetch(),
        retrying: read.isFetching,
      });
    }
  }
  const whole =
    rows !== undefined &&
    asked.every((row) => held.has(row.thread_id) || fetched.has(row.thread_id));
  const now: DrawnPage | undefined = whole
    ? {
        page,
        rows: asked.flatMap((row) => held.get(row.thread_id) ?? fetched.get(row.thread_id) ?? []),
      }
    : undefined;
  // The page as the choice drew it last with every row it asked for read.
  const last = useRef<DrawnPage | undefined>(undefined);
  useLayoutEffect(() => {
    if (on && now !== undefined) last.current = now;
  });
  const drawn = now ?? last.current;
  return {
    busy: on && rows !== undefined && !whole,
    count: rows?.length ?? 0,
    failed: on ? failed : [],
    olderBuild:
      on && older.length > 0
        ? {
            retry: () => {
              for (const read of older) void read.refetch();
            },
            retrying: older.some((read) => read.isFetching),
          }
        : undefined,
    // Keep complete participants and read-mark writers for retained threads whose replacements
    // are unavailable. A current held or fetched thread replaces all its older records.
    read: [
      ...unheld.flatMap((row) => fetched.get(row.thread_id) ?? []),
      ...(on && !whole
        ? (drawn?.rows ?? []).filter(
            (record) => !held.has(record.thread) && !fetched.has(record.thread)
          )
        : []),
    ],
    rows: on && rows !== undefined ? drawn?.rows : undefined,
    shown: drawn?.page ?? page,
    stopped: on && reads.some((read) => (read.isError || read.data === null) && !read.isFetching),
  };
}

/**
 * A choice whose intersection must be counted exactly before it is paged: Mine with With
 * (content SF-7), or Waiting on me under a search, filter or sort (SF-3, SF-9). Read Mine's
 * narrowed routes through their last pages, apply the second actor and optional waiting-thread
 * set, then count and page the matches in the browser. The server accepts one author, so its
 * remaining count alone cannot count the intersection. No default cold-open takes this path.
 */
function useFilteredChoice({
  mine,
  on,
  order,
  page,
  person,
  ready = true,
  routes,
  searching,
  sort,
  threads,
}: {
  readonly mine?: string;
  readonly on: boolean;
  readonly order: ListView["order"];
  readonly page: number;
  readonly person: string | undefined;
  readonly ready?: boolean;
  readonly routes: readonly RouteRead[];
  readonly searching: boolean;
  readonly sort: ListView["sort"];
  readonly threads?: ReadonlySet<string>;
}): ChoicePages {
  useEffect(() => {
    if (!on) return;
    for (const route of routes) {
      if (route.pages !== undefined && route.hasNext && !route.fetching && !route.nextFailed) {
        route.next();
      }
    }
  });
  const whole = on && ready && routes.every((route) => route.pages !== undefined && !route.hasNext);
  const kept = whole
    ? mergeThreads({
        mine,
        order,
        person,
        routes: routes.map((route) => route.pages ?? []),
        shown: Number.MAX_SAFE_INTEGER,
        sort,
      }).rows.filter((record) => threads === undefined || threads.has(record.thread))
    : [];
  const shown = Math.min(page, Math.max(1, Math.ceil(kept.length / THREADS_PAGE)));
  return {
    busy: false,
    count: kept.length,
    failed: on ? failedRoutes(routes, searching) : [],
    olderBuild: on ? olderBuildOf(routes) : undefined,
    read: [],
    rows: whole ? kept.slice((shown - 1) * THREADS_PAGE, shown * THREADS_PAGE) : undefined,
    shown,
    stopped: false,
  };
}

/** What the list draws, as `useThreadLists` answers it. */
export interface ThreadLists {
  /** The choice that is on. */
  readonly choice: ThreadChoice;
  /** What the choice that is on draws under the list's view. */
  readonly view: ChoiceView;
  /** Shows the page after the one shown, and the page before it. */
  readonly next: () => void;
  readonly previous: () => void;
  /** Each record a page or a thread's read that the view holds gives, by the record's id. */
  readonly records: ReadonlyMap<string, ThreadRecord>;
  /** What each row's mark is read from (R7), once every one of those reads has answered. */
  readonly marks: MarkReads | undefined;
  /** Whether each of All's first pages has answered or failed: a record no page holds by then is
   *  one R12's lookups read (R15). All's pages are read whatever choice is on, and none of them
   *  is ever out again with no answer. */
  readonly settled: boolean;
  /** Whether a read of a route's pages is out: a first page, a next page, or the pages read
   *  again after a write (R14). A write can move a thread from one route to another, as a
   *  person's reply takes a thread between agents out of Agents and into All, and the route it
   *  leaves can answer before the one it joins: until that read answers, no page holds the
   *  thread's records, and none of them is gone. */
  readonly reading: boolean;
  /** Each author of the records the view holds, in the order the view met them, whom With offers
   *  after the reader and the issue's agents (content SF-7). */
  readonly people: readonly Actor[];
  /** The reader's login, undefined while its read is out or fails. */
  readonly reader: string | undefined;
  /** Waiting on me's count (content CH-3): its rows, undefined while its read is out or fails. */
  readonly waitingCount: number | undefined;
}

/**
 * The reads and the state of the list (dispatch://INFRA-5704/spec#b-r-view to #b-r-row;
 * dispatch://INFRA-6935, content sections 5 to 7 and 13): the choice that is on and the list's view,
 * which the address names, and the page each choice shows under each view, which the view holds,
 * so a choice or a search turned on again shows the page it showed (content PG-4). A choice reads
 * its own pages when the reader turns it on and not before, and keeps them while the list holds
 * no narrowing (R15, content CH-4); under a narrowing the choice that is on reads its pages
 * under it. All's pages are read under the view whatever choice is on: they hold the records
 * Waiting on me and the record an address opens are drawn from.
 *
 * Every choice draws its rows only once R7's reads have answered as well - the reader's login,
 * the reader's unread threads, the reader's state and the issue's events - so each row is drawn
 * with its mark and none gains one later as a read lands. A failed one of those reads draws its
 * own line, and the rows stand with no mark (content ST-7).
 */
export function useThreadLists(
  issue: IssueDetails,
  choice: ThreadChoice,
  view: ListView
): ThreadLists {
  const { key, project } = issue;
  const [opened, setOpened] = useState<ReadonlySet<ThreadChoice>>(() => new Set([choice]));
  if (!opened.has(choice)) setOpened(new Set([...opened, choice]));
  const [pages, setPages] = useState<Readonly<Record<string, number>>>({});
  const pageKey = JSON.stringify([
    choice,
    view.q,
    view.kind,
    view.state,
    view.with ?? null,
    view.sort,
    view.order,
  ]);
  const page = pages[pageKey] ?? 1;

  // While the login read fails, no row draws a mark or whose turn an open ask is, though a login
  // an earlier read answered is held (content ST-7b).
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const login = viewer.isError ? undefined : viewer.data?.login;
  const replies = useQuery({ ...dashboardRepliesQuery(key), ...EVENT_FRESH });
  const state = useQuery({ ...userStateQuery(), ...EVENT_FRESH });
  const events = useInfiniteQuery({ ...threadEventsQuery(key), ...EVENT_FRESH });

  const narrowed = narrows(view);
  const searching = view.q !== "";
  const narrowing = pageNarrowing(view.q, view.sort, view.order);
  const plans = routePlans(view);
  // A choice turned on once keeps its pages fresh while no narrowing stands (R15).
  const live = (one: ThreadChoice) => choice === one || (opened.has(one) && !narrowed);
  const all = useRouteReads(
    "all",
    key,
    plans,
    { author: view.with, narrowing, person: "in" },
    true
  );
  // Mine's keys name the reader's login, and with none they would be All's own, so its reads
  // stand off until the login has answered. Waiting on me under a narrowing reads them too.
  const mineOn = login !== undefined && (live("mine") || (choice === "waiting" && narrowed));
  const mine = useRouteReads(
    "mine",
    key,
    plans,
    { author: login, narrowing, person: "in" },
    mineOn
  );
  const agents = useRouteReads(
    "agents",
    key,
    routePlans(view, true),
    { author: view.with, narrowing, person: "none" },
    live("agents")
  );

  const allPages = useMergedChoice({
    on: choice === "all",
    order: view.order,
    page,
    routes: all,
    searching,
    sort: view.sort,
  });
  // Mine is the one drawn while it is chosen with no With, and is merged then, but it draws a row
  // only once the reader's login has answered.
  const mineMerged = useMergedChoice({
    mine: login,
    on: choice === "mine" && view.with === undefined,
    order: view.order,
    page,
    ready: login !== undefined,
    routes: mine,
    searching,
    sort: view.sort,
  });
  const mineFiltered = useFilteredChoice({
    mine: login,
    on: choice === "mine" && login !== undefined && view.with !== undefined,
    order: view.order,
    page,
    person: view.with,
    routes: mine,
    searching,
    sort: view.sort,
  });
  const minePages = view.with === undefined ? mineMerged : mineFiltered;
  const agentsPages = useMergedChoice({
    on: choice === "agents",
    order: view.order,
    page,
    routes: agents,
    searching,
    sort: view.sort,
  });
  const allHeld = useHeldThreads(all);
  const mineHeld = useHeldThreads(mine);
  const agentsHeld = useHeldThreads(agents);
  // Each thread's records from the first route that holds it, All's, then Mine's once the login
  // has answered, then Agents'.
  const held = new Map<string, readonly ThreadRecord[]>();
  const groups = login === undefined ? [allHeld, agentsHeld] : [allHeld, mineHeld, agentsHeld];
  for (const group of groups) {
    for (const [thread, records] of group) {
      if (!held.has(thread)) held.set(thread, records);
    }
  }
  const settled = all.every((route) => route.pages !== undefined || route.error !== null);
  const waiting = replies.isError ? undefined : waitingRows(replies.data, project);
  const waitingPages = useWaitingChoice({
    held,
    heldSettled: settled,
    issueKey: key,
    on: choice === "waiting" && !narrowed,
    page,
    rows: waiting,
  });
  const waitingNarrowed = useFilteredChoice({
    on: choice === "waiting" && narrowed && login !== undefined,
    order: view.order,
    page,
    person: view.with,
    ready: waiting !== undefined,
    routes: mine,
    searching,
    sort: view.sort,
    threads: waiting === undefined ? undefined : new Set(waiting.map((row) => row.thread_id)),
  });

  const markFailed = viewer.isError || replies.isError || state.isError || events.isError;
  // One object while its reads hold the same answers, so a record's marks are counted again only
  // once one of them changes (`ThreadRecord`'s `unread`).
  const marks = useMemo<MarkReads | undefined>(
    () =>
      markFailed ||
      login === undefined ||
      replies.data === undefined ||
      state.data === undefined ||
      events.data === undefined
        ? undefined
        : {
            events: events.data,
            issueKey: key,
            issueOpen: issue.closed_at === null,
            reader: login,
            replies: replies.data,
            state: state.data,
          },
    [events.data, issue.closed_at, key, login, markFailed, replies.data, state.data]
  );
  // Each of R7's reads that failed draws its own line under every choice (content ST-7): the
  // reader's unread threads, the login, and the state and the events the marks are counted from.
  const markFailures: FailedRead[] = [];
  if (replies.isError) {
    markFailures.push({
      failure: replies.errorUpdateCount,
      id: "replies",
      message: ANSWER_LINES.threads_replies_unreadable,
      retry: () => void replies.refetch(),
      retrying: replies.isFetching,
    });
  }
  if (viewer.isError) {
    markFailures.push({
      failure: viewer.errorUpdateCount,
      id: "viewer",
      message: ANSWER_LINES.threads_login_unreadable,
      retry: () => void viewer.refetch(),
      retrying: viewer.isFetching,
    });
  }
  if (state.isError || events.isError) {
    markFailures.push({
      failure: state.errorUpdateCount + events.errorUpdateCount,
      id: "marks",
      message: ANSWER_LINES.threads_marks_unreadable,
      retry: () => {
        if (state.isError) void state.refetch();
        if (events.isError) void events.refetch();
      },
      retrying: state.isFetching || events.isFetching,
    });
  }

  const choices: Readonly<Record<ThreadChoice, ChoicePages>> = {
    agents: agentsPages,
    all: allPages,
    mine: minePages,
    waiting: narrowed ? waitingNarrowed : waitingPages,
  };
  const on = choices[choice];
  const lastPage = Math.max(1, Math.ceil(on.count / THREADS_PAGE));
  // A write that empties the pages past the one shown leaves the reader on the last page there is.
  if (on.rows !== undefined && !on.busy && page > lastPage) {
    setPages((before) => ({ ...before, [pageKey]: lastPage }));
  }
  const step = (by: number) => {
    const to = on.shown + by;
    if (on.busy || on.rows === undefined || to < 1 || to > lastPage) return;
    setPages((before) => ({ ...before, [pageKey]: to }));
  };

  const records = new Map<string, ThreadRecord>();
  for (const record of [...[...held.values()].flat(), ...waitingPages.read]) {
    if (!records.has(record.id)) records.set(record.id, record);
  }
  const people = new Map<string, Actor>();
  for (const record of records.values()) {
    for (const author of record.authors) {
      if (!people.has(author.id)) people.set(author.id, author);
    }
  }
  // A page past the first stays as it was drawn while the reader stays on it (content PG-5, the
  // state table's "All on page 2"): each row keeps its place, drawn from its newest record, and a
  // row a write moves onto the page waits until the reader steps to it again. The first page is
  // live (R14): a write moves its thread first there, and the row it pushes out goes on.
  const pinned = useRef<{
    readonly ids: readonly string[];
    readonly key: string;
    readonly page: number;
  }>(undefined);
  const pin = pinned.current;
  const fresh = new Map((on.rows ?? []).map((record) => [record.id, record]));
  const pageRows =
    on.rows !== undefined &&
    !on.busy &&
    on.shown > 1 &&
    pin !== undefined &&
    pin.key === pageKey &&
    pin.page === on.shown
      ? pin.ids.flatMap((id) => {
          const record = fresh.get(id) ?? records.get(id);
          return record === undefined ? [] : [record];
        })
      : on.rows;
  useLayoutEffect(() => {
    if (pageRows !== undefined && !on.busy) {
      pinned.current = { ids: pageRows.map((record) => record.id), key: pageKey, page: on.shown };
    }
  });
  return {
    choice,
    marks,
    next: () => step(1),
    people: [...people.values()],
    previous: () => step(-1),
    reader: login,
    reading: [...all, ...mine, ...agents].some((route) => route.fetching),
    records,
    settled,
    view: {
      busy: on.busy,
      count: on.count,
      failed: [...markFailures, ...on.failed],
      olderBuild: on.olderBuild,
      page: on.shown,
      pages: lastPage,
      // A row is drawn once its mark is known, or once a read the mark needs has failed.
      rows: marks === undefined && !markFailed ? undefined : pageRows,
      stopped: on.stopped,
    },
    waitingCount: waiting?.length,
  };
}

/** The line each choice draws where it holds no row and nothing narrows it (content ST-3 to
 *  ST-5). */
const EMPTY_LINES: Readonly<Record<ThreadChoice, string>> = {
  agents: EMPTY_STATE_LINES.threads_agents,
  all: EMPTY_STATE_LINES.threads,
  mine: EMPTY_STATE_LINES.threads_mine,
  waiting: EMPTY_STATE_LINES.threads_waiting,
};

/** A control of a line of the list, as small as the line: Retry, Clear search, Clear filters, at
 *  the pointer's height (`THREADS_CONTROL_START`). */
const LINE_CONTROL = `${THREADS_CONTROL_START} ${pageMutedText}`;

/** Where a part of Threads stays at the top of the page's scroll: under what stays of the page,
 *  its band and its view row. At 760 px and below both heights name the same row (`styles.css`'s
 *  `scroll-padding-top`), so the top is the larger of the two, never their sum, which put a
 *  row's height of the page between the band and the part. */
export const PAGE_PINNED_TOP =
  "sticky top-[max(var(--issue-identity-height,0px),var(--issue-view-row-height,0px))]";

/** The list's head, which stays at the top of the page's scroll in one column. */
const PINNED_HEAD = `${PAGE_PINNED_TOP} z-[5]`;

/**
 * The band the `Pager` stands in, at the foot of the list's view: pinned at the window's foot in
 * one column, and at the list's own foot in the split, its hairline on top and a shade lifting it
 * off the rows that pass under it (content PG-2). The shade is the issue header's own
 * (`--color-header-shadow`), cast upward, since the band is the same pinned band at the list's
 * foot that the header is at the page's top. The `Pager` takes no class of its own, so the band
 * gives it its rule, its ground and its room.
 */
const PAGER_BAND =
  "sticky bottom-0 z-[2] flex-none [&>*]:border-t [&>*]:border-page-line [&>*]:bg-page-paper [&>*]:px-4 [&>*]:py-2 [&>*]:shadow-[0_-8px_16px_-8px_var(--color-header-shadow)]";

/**
 * The list column (dispatch://INFRA-6935, content SF-1, sections 6, 7 and 13): the bar, then the
 * lines of the reads that failed, then the rows of the page shown, or the line that stands in
 * their place, then the `Pager`. Its groups, top to bottom: the bar; the failed reads' lines; the
 * rows or their line; the `Pager`.
 *
 * Beside a record (`split`) the column ends at the window's foot and its rows scroll inside it,
 * between the bar and the `Pager`; alone it runs down the page, its bar pinned at the top of the
 * page's scroll and its `Pager` at the window's foot. A new page starts at the list's top. The
 * row of the record open, or last opened, is marked current (content ROW-13), and beside the
 * record the list scrolls its own column to it. `j` and `k`, or the arrows, move between the rows,
 * and Enter opens one (content ROW-16).
 */
export function ThreadList({
  current,
  issue,
  lists,
  onChange,
  onNewThread,
  route,
  scroll,
  split,
  view,
}: {
  /** The record whose row is marked current: the one open, or the one last opened. */
  readonly current: string | undefined;
  readonly issue: IssueDetails;
  readonly lists: ThreadLists;
  /** Writes what a control changes of the list's view into the address. */
  readonly onChange: (next: ListChange) => void;
  /** Opens New thread (R10). */
  readonly onNewThread: () => void;
  /** The address, which each row's link keeps the list's query of. */
  readonly route: ThreadsRoute;
  /** The page's scroll the list stood at, where it stands alone in one column (content PH-4): it
   *  notes the scroll there and gives it back as it comes again; none in the split, and none in a
   *  column wide enough for the split, where opening a record leaves the list where it is. */
  readonly scroll?: RefObject<number>;
  /** Whether the list stands beside a record. */
  readonly split: boolean;
  readonly view: ListView;
}): ReactNode {
  const { choice, marks } = lists;
  const shown = lists.view;
  const column = useRef<HTMLDivElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const rowBox = useOneLineBox(column);

  // A new page starts at the list's top (content PG-6). Its held rows cannot consume that move
  // while the requested page is busy. Once complete, align its new first row under the sticky
  // head, even when it was already visible farther down the window. In the split only the list's
  // own scroll moves. Both writes go through the page's place-keeping. Alone, a Pager step owns
  // the page's scroll from its press, before the commit that draws the new page, through that
  // move (`holdPageScroll`): a probe at 2560 px found the new first row out of view with the
  // browser's own anchoring on, and in view with it off. A step that ends with no row to place
  // lets the page's scroll go there: its page drawn with no row, or its wait stopped short of it.
  const head = useRef<HTMLDivElement>(null);
  const pageDrawn = useRef(shown.page);
  // The step's hold, and whether the step has placed its page's first row, after which the hold
  // only settles.
  const pageStep = useRef<{ readonly hold: PageScrollHold; placed: boolean } | undefined>(
    undefined
  );
  const stepPage = (step: () => void) => {
    if (!split) {
      pageStep.current?.hold.release();
      pageStep.current = { hold: holdPageScroll(), placed: false };
    }
    step();
  };
  // A Retry of the read a stopped step waits on takes that step up again, under a hold of its own.
  const resume = (retry: () => void) => (shown.stopped ? () => stepPage(retry) : retry);
  useEffect(() => () => pageStep.current?.hold.release(), []);
  useLayoutEffect(() => {
    const step = pageStep.current;
    const waiting = step !== undefined && !step.placed ? step : undefined;
    if (shown.busy || shown.rows === undefined) {
      // The page before stays drawn while the requested page reads, and under the line of a read
      // the page waits on that failed: that wait has stopped, and the step ends.
      if (shown.stopped) waiting?.hold.release();
      return;
    }
    if (pageDrawn.current !== shown.page) {
      if (split) {
        if (scroller.current !== null) {
          putTheBoxAt(scroller.current, 0);
          pageDrawn.current = shown.page;
        }
      } else {
        const first = scroller.current?.querySelector<HTMLElement>("[data-thread-row]");
        if (first !== null && first !== undefined && head.current !== null) {
          pageDrawn.current = shown.page;
          const under = head.current.getBoundingClientRect().bottom;
          moveTheBox(null, first.getBoundingClientRect().top - under);
          if (waiting !== undefined) {
            waiting.placed = true;
            waiting.hold.settle();
          }
          return;
        }
      }
    }
    // The requested page is drawn whole with no new first row to place: it holds no row, or the
    // list is back on the page it last placed. The step ends here.
    waiting?.hold.release();
  }, [shown.busy, shown.page, shown.rows, shown.stopped, split]);

  // Beside the record, the list's own column shows the record's row where its page holds it,
  // once for each record. The column owns this move even before it first overflows.
  const shownRow = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    if (!split || current === undefined || shownRow.current === current) return;
    const box = scroller.current;
    if (box === null) return;
    const drawnRows = box.querySelectorAll<HTMLElement>("[data-thread-row]");
    const row = [...drawnRows].find((one) => one.getAttribute("data-thread-row") === current);
    if (row === undefined) return;
    shownRow.current = current;
    moveTheBox(box, nearestScroll(row.getBoundingClientRect(), placingPort(box)));
  });

  // Restore after the rows have their measured width. The restore owns native anchoring through
  // its own rendering update and the header change it causes (`holdPageScroll`).
  // The list alone in one column runs down the page, so the page is the box it notes and gives
  // back (`whereTheReaderIs`, `putTheBoxAt`).
  const restored = useRef(false);
  const rows = shown.rows;
  const readyToRestore = rowBox !== undefined && rows !== undefined;
  useLayoutEffect(() => {
    if (scroll === undefined) return;
    let releaseAnchoring: (() => void) | undefined;
    if (!restored.current) {
      if (!readyToRestore) return;
      restored.current = true;
      if (scroll.current > 0) {
        const hold = holdPageScroll();
        putTheBoxAt(null, scroll.current);
        hold.settle();
        releaseAnchoring = hold.release;
      }
    }
    const note = () => {
      scroll.current = whereTheReaderIs(null);
    };
    note();
    window.addEventListener("scroll", note, { passive: true });
    return () => {
      window.removeEventListener("scroll", note);
      releaseAnchoring?.();
    };
  }, [readyToRestore, scroll]);

  // `j` and `k`, or the arrows, move the focus from a row's link to the next or the previous
  // row's; Enter on it opens the record, as a link's press does.
  const moveFocus = (event: KeyboardEvent<HTMLOListElement>) => {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    const by =
      event.key === "j" || event.key === "ArrowDown"
        ? 1
        : event.key === "k" || event.key === "ArrowUp"
          ? -1
          : 0;
    if (by === 0) return;
    const links = [...event.currentTarget.querySelectorAll<HTMLElement>("[data-thread-row] a")];
    const active = document.activeElement;
    const at = active instanceof HTMLElement ? links.indexOf(active) : -1;
    const next = at === -1 ? undefined : links[at + by];
    if (next === undefined) return;
    event.preventDefault();
    next.focus();
  };

  const narrowing = filterCount(view);
  const first = (shown.page - 1) * THREADS_PAGE + 1;
  let body: ReactNode = null;
  if (rows === undefined) {
    body =
      shown.failed.length === 0 && shown.olderBuild === undefined ? (
        <p className={`px-4 py-2 text-sm ${pageMutedText}`} role="status" {...pageChrome}>
          {THREADS_WORDS.loading_list}
        </p>
      ) : null;
  } else if (rows.length === 0) {
    body =
      shown.failed.length > 0 ? null : (
        <p className={`px-4 py-2 text-sm ${pageMutedText}`} data-thread-empty="">
          {view.q !== "" ? (
            <>
              <span {...pageChrome}>{THREADS_ANSWERS.no_match.before}</span>
              <span {...authorText}>{view.q}</span>
              <span {...pageChrome}>{THREADS_ANSWERS.no_match.after}</span>{" "}
              <button className={LINE_CONTROL} onClick={() => onChange({ q: "" })} type="button">
                {THREADS_WORDS.clear_search}
              </button>
            </>
          ) : narrowing > 0 ? (
            <>
              <span {...pageChrome}>{EMPTY_STATE_LINES.threads_filtered}</span>{" "}
              <button
                className={LINE_CONTROL}
                onClick={() => onChange({ filters: {} })}
                type="button"
              >
                {THREADS_WORDS.clear_filters}
              </button>
            </>
          ) : (
            <span {...pageChrome}>{EMPTY_LINES[choice]}</span>
          )}
        </p>
      );
  } else {
    body = (
      <ol className="min-w-0" onKeyDown={moveFocus}>
        {rows.map((record) => (
          <ThreadRow
            artifacts={issue.artifacts ?? undefined}
            box={rowBox}
            current={record.id === current}
            href={buildIssuePath({ ...route, record: record.id })}
            issueKey={issue.key}
            key={record.id}
            mark={marks === undefined ? undefined : recordMark(record, marks)}
            reader={lists.reader}
            record={record}
          />
        ))}
      </ol>
    );
  }

  return (
    <div
      className={
        split ? "flex h-full min-h-0 min-w-0 flex-col overflow-hidden" : "flex min-w-0 flex-col"
      }
      data-thread-list=""
      ref={column}
    >
      {/* The list's head holds the choices, the bar's switch, under the mark their readers find
          them by (`data-thread-choices`). */}
      <div
        className={`${split ? "flex-none" : PINNED_HEAD} px-4 py-2 ${pagePaperBg}`}
        data-thread-choices=""
        ref={head}
      >
        <ThreadsBar
          choice={choice}
          onChange={onChange}
          issue={issue}
          onNewThread={onNewThread}
          people={lists.people}
          reader={lists.reader}
          view={view}
          waitingCount={lists.waitingCount}
        />
      </div>
      <div
        className={
          split
            ? "min-h-0 flex-[0_1_auto] overflow-x-hidden overflow-y-auto overscroll-contain"
            : "min-w-0"
        }
        ref={scroller}
      >
        {shown.failed.map((read) => (
          <div className="px-4 py-2" key={read.id}>
            <FailedReadLine
              controlClassName={THREADS_CONTROL}
              failure={read.failure}
              inlineAction
              message={read.message}
              onRetry={read.id === PAGE_READS_LINE ? resume(read.retry) : read.retry}
              retrying={read.retrying}
            />
          </div>
        ))}
        {shown.olderBuild === undefined ? null : (
          <div className="px-4 py-2">
            <FailedReadLine
              controlClassName={THREADS_CONTROL}
              inlineAction
              message={ANSWER_LINES.threads_older_build}
              onRetry={resume(shown.olderBuild.retry)}
              retrying={shown.olderBuild.retrying}
            />
          </div>
        )}
        {body}
      </div>
      {rows === undefined || rows.length === 0 ? null : (
        <div className={PAGER_BAND}>
          <Pager
            counted={{
              busy: shown.busy,
              canNext: !shown.busy && shown.page < shown.pages,
              canPrevious: !shown.busy && shown.page > 1,
              count: `${THREADS_WORDS.pager.count} ${first}–${first + rows.length - 1} ${THREADS_WORDS.pager.of} ${shown.count}`,
              onNext: () => stepPage(lists.next),
              onPrevious: () => stepPage(lists.previous),
              page: shown.page,
              pages: shown.pages,
            }}
            size="page"
            testId="threads-pager"
          />
        </div>
      )}
    </div>
  );
}
