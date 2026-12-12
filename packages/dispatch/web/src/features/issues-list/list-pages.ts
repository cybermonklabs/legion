import {
  hashKey,
  notifyManager,
  type Query,
  type QueryClient,
  queryOptions,
  replaceEqualDeep,
  useQueries,
} from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import { api, type ListIssuesV2Page, type ListIssuesV2Query } from "../../api/client";
import { boardMovesSettled } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { EVENT_FRESH } from "../refs/reference-target";
import {
  ISSUE_LIST_PAGE_SIZE,
  issuesListQueryKey,
  type ListAddress,
  listParameters,
  listParameterValues,
} from "./list-declaration";
import { compareListIssues, type ListIssue, listPosition } from "./list-order";
import { countListRead, listEventMark, markListPageRead } from "./list-refresh";

/** A page as the list holds it: the server's answer, its `items` the page's own rows, and
 *  `overlap` the row the answer began with, the last row held before the page (null on the first
 *  page). Every answer's `offset` is 0 and its `total` the count of the whole filtered list. */
export type ListPage = ListIssuesV2Page & {
  readonly overlap: ListIssue | null;
  /** The rows were placed locally, not answered by the server. Rank reads wait for that answer;
   *  a rollback restores the unmarked page and a server answer carries no placement mark. */
  readonly rankPlacement?: true;
};

/** The request for the page at `place`, with `before` the rows held before it. Values come from
 *  the declaration, including Mine/Triage's fixed filters; the v2 document checks each
 *  parameter's type, and no v1 list or unbounded read serves this feature. The first page reads
 *  from the start. A later page reads one row more than a page holds, after the next-to-last row
 *  held before it, so that its first row is the last row held before it
 *  (`listPageParameters`). */
function pageRequest(
  address: ListAddress,
  place: number,
  before: readonly ListIssue[]
): ListIssuesV2Query {
  const parameters = listParameters(address);
  const values = (name: string) => listParameterValues(parameters, name);
  const position = place === 0 ? undefined : before.at(-2);
  return {
    project: values("project"),
    status: values("status"),
    priority: values("priority"),
    label: values("label"),
    without_label: values("without_label"),
    assignee: values("assignee"),
    ...(values("pinned").length > 0 ? { pinned: true } : {}),
    ...(values("roots").length > 0 ? { roots: true } : {}),
    ...(values("parent").length > 0 ? { parent: values("parent")[0] } : {}),
    ...(values("ancestor").length > 0 ? { ancestor: values("ancestor")[0] } : {}),
    ...(values("group").length > 0 ? { group: address.group } : {}),
    sort: address.sort,
    limit: place === 0 ? ISSUE_LIST_PAGE_SIZE : ISSUE_LIST_PAGE_SIZE + 1,
    ...(position === undefined ? {} : { after: listPosition(position, address) }),
  };
}

/** The page at `place` of the list `address` names. Its fetch reads the page in the list's wave
 *  (`readListPage`): the fetch is the scheduler's or a mount's, so every rule of
 *  `api/query-refresh.ts` holds for each read, and its answer is what the wave shows. The list
 *  overrides the app's automatic retry: a failed read shows Retry instead of sending another
 *  request. Events, Retry and scrolling to an unread page can start another wave. */
export function issueListPageQuery(address: ListAddress, place: number) {
  return queryOptions({
    ...EVENT_FRESH,
    queryKey: issuesListQueryKey(address, place),
    queryFn: async (context): Promise<ListPage> => {
      await boardMovesSettled(context);
      context.signal.throwIfAborted();
      return readListPage(context.client, address, place, context.signal);
    },
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchInterval: false,
    retry: false,
  });
}

/** One fetch of one page, waiting for a wave to read its page. */
interface PageFetch {
  readonly place: number;
  readonly signal: AbortSignal;
  readonly show: (page: ListPage) => void;
  readonly fail: (reason: unknown) => void;
}

/** One list's waves, per client and canonical list. */
interface ListChain {
  readonly client: QueryClient;
  readonly address: ListAddress;
  readonly identity: string;
  /** Pages owed a read that a wave read, or was to read, and did not show: the next wave reads
   *  them. */
  readonly marks: Set<number>;
  /** The fetches whose page no wave has read yet, by place. */
  readonly fetches: Map<number, PageFetch>;
  running: boolean;
  /** Wakes a wave waiting for a page's fetch: a fetch came or was aborted, or a query lost an
   *  observer or left the cache. */
  wake: (() => void) | undefined;
}

const chains = new WeakMap<QueryClient, Map<string, ListChain>>();

/** What one wave did: the page it started at, the pages it read, in order, and how it ended:
 *  `shown`, or why it showed nothing (`Unshown`). */
export interface ListWave {
  readonly start: number;
  readonly read: readonly number[];
  readonly ended: "shown" | Unshown["kind"];
}

const waveWatchers = new WeakMap<QueryClient, Set<(wave: ListWave) => void>>();

/** Calls `watch` with each wave of `client`'s lists as it ends, until the function it answers is
 *  called. The refresh's model test counts the list's reads and waves through it
 *  (`list-refresh.test.ts`); the page itself watches nothing. */
export function watchListWaves(client: QueryClient, watch: (wave: ListWave) => void): () => void {
  const watchers = waveWatchers.get(client) ?? new Set();
  waveWatchers.set(client, watchers);
  watchers.add(watch);
  return () => {
    watchers.delete(watch);
  };
}

function chainFor(client: QueryClient, address: ListAddress): ListChain {
  const identity = hashKey([listParameters(address)]);
  let lists = chains.get(client);
  if (lists === undefined) {
    lists = new Map();
    chains.set(client, lists);
  }
  let chain = lists.get(identity);
  if (chain === undefined) {
    chain = {
      address,
      client,
      fetches: new Map(),
      identity,
      marks: new Set(),
      running: false,
      wake: undefined,
    };
    lists.set(identity, chain);
  }
  return chain;
}

/** A fetch of the page at `place`: it waits for a wave to read the page, and answers what the wave
 *  shows, the page the list holds if the wave shows nothing, or the wave's failure. A page the list
 *  holds no answer of yet keeps its fetch out until a wave shows it. */
function readListPage(
  client: QueryClient,
  address: ListAddress,
  place: number,
  signal: AbortSignal
): Promise<ListPage> {
  const chain = chainFor(client, address);
  const { promise, resolve, reject } = Promise.withResolvers<ListPage>();
  const abort = () => {
    if (chain.fetches.get(place) === request) chain.fetches.delete(place);
    reject(signal.reason);
    chain.wake?.();
  };
  const request: PageFetch = {
    place,
    signal,
    show: (page) => {
      signal.removeEventListener("abort", abort);
      resolve(page);
    },
    fail: (reason) => {
      signal.removeEventListener("abort", abort);
      reject(reason);
    },
  };
  signal.addEventListener("abort", abort, { once: true });
  chain.fetches.get(place)?.fail(new Error(`a newer fetch of page ${place} replaced this one`));
  chain.fetches.set(place, request);
  chain.wake?.();
  if (!chain.running) void runWaves(chain);
  return promise;
}

/** Runs one wave after another while a fetch waits, or a failed wave restarts. A wave that throws
 *  fails every fetch still waiting, so no page's fetch is left out. */
async function runWaves(chain: ListChain): Promise<void> {
  chain.running = true;
  // A wave waiting for a page's fetch looks again at each change of the cache: a fetch that
  // began or ended, an observer that left, a query removed.
  const stop = chain.client.getQueryCache().subscribe(() => chain.wake?.());
  try {
    let restart = false;
    while (restart || chain.fetches.size > 0) restart = await wave(chain);
  } catch (error) {
    for (const request of chain.fetches.values()) request.fail(error);
    chain.fetches.clear();
  } finally {
    stop();
    chain.running = false;
    chain.wake = undefined;
    if (chain.marks.size === 0 && chain.fetches.size === 0) {
      chains.get(chain.client)?.delete(chain.identity);
    }
  }
}

/** The list's pages in the cache, in chain order from the first: each page up to the last one an
 *  observer renders or a fetch reads, stopping before the first that holds no answer and has no
 *  fetch out. A deeper page a past visit left in the cache is no page of the chain. */
function chainPages(chain: ListChain): Query[] {
  const byPlace = new Map<number, Query>();
  let last = -1;
  for (const query of chain.client.getQueryCache().findAll({ queryKey: ["issues-list"] })) {
    const place = query.queryKey[2];
    if (typeof place !== "number" || hashKey([query.queryKey[1]]) !== chain.identity) continue;
    byPlace.set(place, query);
    if (query.isActive() || chain.fetches.has(place)) last = Math.max(last, place);
  }
  const pages: Query[] = [];
  for (let place = 0; place <= last; place += 1) {
    const query = byPlace.get(place);
    if (query === undefined || (query.state.data === undefined && !chain.fetches.has(place))) {
      break;
    }
    pages.push(query);
  }
  return pages;
}

/** The fetch that reads the page `query` holds: one already waiting, else one the shared
 *  scheduler starts, so that each read keeps its bounds - at most one fetch of a page a second,
 *  none while the tab is hidden. A fetch already out (one waiting for a board move to settle)
 *  is waited for, not asked again. `aborted` when a fetch of the wave was aborted, and
 *  `unreachable` when the page lost its observers or left the cache, so that no fetch will come:
 *  either way the wave ends with nothing shown. */
async function pageFetch(
  chain: ListChain,
  query: Query,
  participants: readonly PageFetch[]
): Promise<PageFetch | "aborted" | "unreachable"> {
  const place = query.queryKey[2] as number;
  for (;;) {
    const request = chain.fetches.get(place);
    if (request !== undefined) {
      chain.fetches.delete(place);
      return request;
    }
    if (participants.some(({ signal }) => signal.aborted)) return "aborted";
    if (!query.isActive() || chain.client.getQueryCache().get(query.queryHash) !== query) {
      return "unreachable";
    }
    // Asking again while the scheduler holds the fetch back changes nothing: it owes one fetch.
    if (query.state.fetchStatus === "idle") {
      refreshQueries(chain.client, [{ queryKey: query.queryKey, exact: true }]);
    }
    if (chain.fetches.has(place)) continue;
    const woken = Promise.withResolvers<void>();
    chain.wake = woken.resolve;
    await woken.promise;
    chain.wake = undefined;
  }
}

/** The page `answer` gives for `place`, or undefined when its first row is not the last row held
 *  before it, `before`'s last, in its key and its complete position. With no row before it, the
 *  answer must hold none either. */
function answeredPage(
  answer: ListIssuesV2Page,
  place: number,
  before: readonly ListIssue[],
  address: ListAddress
): ListPage | undefined {
  if (place === 0) return { ...answer, overlap: null };
  const [overlap, ...own] = answer.items ?? [];
  const last = before.at(-1);
  if (last === undefined) return overlap === undefined ? { ...answer, overlap: null } : undefined;
  if (overlap === undefined || listPosition(overlap, address) !== listPosition(last, address)) {
    return undefined;
  }
  return { ...answer, items: own, overlap };
}

/** The first place where `pages`, the list from its first page, holds a key twice or a row that
 *  does not sort after the row before it: the pages of the two rows, the earlier first. */
function misordered(
  pages: readonly (ListPage | undefined)[],
  address: ListAddress
): readonly [number, number] | undefined {
  const seen = new Map<string, number>();
  let previous: { readonly row: ListIssue; readonly place: number } | undefined;
  for (const [place, page] of pages.entries()) {
    for (const row of page?.items ?? []) {
      const first = seen.get(row.key);
      if (first !== undefined) return [first, place];
      if (previous !== undefined && compareListIssues(previous.row, row, address) >= 0) {
        return [previous.place, place];
      }
      seen.set(row.key, place);
      previous = { row, place };
    }
  }
  return undefined;
}

/** How a wave ended without showing what it read. */
type Unshown =
  /** A boundary moved: an answer's first row was not the last row held before it, or the list
   *  it would show failed its check at a page this wave did not read, or read before the last
   *  event came. The next wave starts at once, from the earliest of `marks`, through a fetch
   *  the scheduler starts. */
  | { readonly kind: "moved"; readonly marks: readonly number[] }
  /** The list it would show failed its check although this wave read every page from the
   *  failing pair on after the last event came: no read mends it before an event comes, whose
   *  wave reads `marks`. */
  | { readonly kind: "misordered"; readonly marks: readonly number[] }
  /** A held page changed meanwhile, as a move's placement writes one; the move's reads follow. */
  | { readonly kind: "changed" }
  | { readonly kind: "failed"; readonly error: unknown; readonly request: PageFetch }
  /** A fetch of the wave was aborted, or no fetch will come of the page at `unreachable`: then
   *  no page after it can be read either. */
  | { readonly kind: "abandoned"; readonly unreachable?: number };

/** Ends a wave that shows nothing. The pages it read stay marked for the next wave. A fetch it
 *  took answers the page the list holds. A fetch of a page the list holds no answer of yet waits
 *  for the next wave when a boundary moved or a held page changed, and otherwise fails: so no
 *  wave reads such a page again at once over an answer no read can mend. A failed read fails
 *  every fetch still waiting for that page or a page after it, each of which reads after its
 *  rows, and leaves their pages marked: no fetch is left for the next wave to take, so no page is
 *  read again until an event marks one, a Retry asks for the failed pages, or the reader scrolls
 *  to a page the list does not hold. Answers whether the next wave starts at once. */
function showNothing(
  chain: ListChain,
  pages: readonly Query[],
  participants: readonly PageFetch[],
  read: ReadonlySet<number>,
  unshown: Unshown
): boolean {
  for (const place of read) chain.marks.add(place);
  if (unshown.kind === "moved" || unshown.kind === "misordered") {
    for (const place of unshown.marks) chain.marks.add(place);
  }
  if (unshown.kind === "abandoned" && unshown.unreachable !== undefined) {
    for (const [place, request] of chain.fetches) {
      if (place < unshown.unreachable) continue;
      chain.fetches.delete(place);
      request.fail(new Error(`page ${unshown.unreachable} of the list is no longer read`));
    }
  }
  if (unshown.kind === "failed") {
    for (const [place, request] of chain.fetches) {
      if (place < unshown.request.place) continue;
      chain.fetches.delete(place);
      chain.marks.add(place);
      request.fail(unshown.error);
    }
  }
  for (const request of participants) {
    if (request.signal.aborted) continue;
    const held = pages[request.place]?.state.data as ListPage | undefined;
    if (unshown.kind === "failed" && (request === unshown.request || held === undefined)) {
      request.fail(unshown.error);
    } else if (held !== undefined) {
      request.show(held);
    } else if (unshown.kind === "moved" || unshown.kind === "changed") {
      chain.fetches.set(request.place, request);
    } else if (unshown.kind === "misordered") {
      request.fail(new Error(`page ${request.place} of the list came out of the list's order`));
    } else {
      request.fail(new Error(`the list's pages before page ${request.place} are no longer read`));
    }
  }
  return unshown.kind === "moved";
}

/**
 * One staged wave of the list's reads by position. It starts at the earliest
 * marked page: one whose fetch waits, that an event marked (its query is invalidated), that an
 * earlier wave left marked, or that the list holds no answer of yet. From there on it builds a
 * staged chain the list does not show. Page by page in order, it reads a marked page from the
 * staged page before it, and reads an unmarked page only when the staged pages before it hold
 * another set of keys than the held pages before it held; else it keeps the held page, with its
 * overlap row set to the last row staged before it. It keeps an answer only when its first row
 * is that last row, in its key and its complete position; else it ends with nothing shown, and
 * the next wave starts from the page before. Once each page is read or kept, it checks the whole
 * list it would show, from the first page, which is the staged chain and the held pages before
 * it: no key twice, each row after the row before it (`misordered`). When that holds, and no held
 * page changed meanwhile, it shows the staged chain in one step; else it shows nothing, and the
 * next wave starts from the earlier page of the first pair that failed - unless this wave read
 * every page from there on after the last event came (`listEventMark`), when no read mends the
 * list before a new event comes, and the marks wait for that event's wave. An event during a
 * wave marks pages for the next one. Answers whether the next wave starts at once.
 */
async function wave(chain: ListChain): Promise<boolean> {
  const { address, client } = chain;
  const pages = chainPages(chain);
  const held = pages.map((query) => query.state.data as ListPage | undefined);
  for (const [place, request] of chain.fetches) {
    if (place < pages.length) continue;
    // No page before it is held, so there is no row to read it after.
    chain.fetches.delete(place);
    request.fail(new Error(`the list holds no page before page ${place}`));
  }
  const marked = (place: number) =>
    chain.fetches.has(place) ||
    chain.marks.has(place) ||
    held[place] === undefined ||
    pages[place]!.state.isInvalidated;
  const start = pages.findIndex((_query, place) => marked(place));
  if (start === -1) return false;
  const participants: PageFetch[] = [];
  const read = new Set<number>();
  const sent = new Map<number, number>();
  const staged: ListPage[] = [];
  const rows = held.slice(0, start).flatMap((page) => page?.items ?? []);
  const report = (ended: ListWave["ended"]) => {
    for (const watch of waveWatchers.get(client) ?? []) watch({ start, read: [...read], ended });
  };
  const nothing = (unshown: Unshown) => {
    report(unshown.kind);
    return showNothing(chain, pages, participants, read, unshown);
  };
  // The keys the staged pages hold less those the held pages held, from `start` on.
  const difference = new Map<string, number>();
  let differing = 0;
  const count = (items: readonly ListIssue[] | null | undefined, by: 1 | -1) => {
    for (const { key } of items ?? []) {
      const was = difference.get(key) ?? 0;
      const now = was + by;
      if (now === 0) difference.delete(key);
      else difference.set(key, now);
      differing += Number(now !== 0) - Number(was !== 0);
    }
  };
  for (let place = start; place < pages.length; place += 1) {
    const page = held[place];
    if (page !== undefined && differing === 0 && !marked(place)) {
      // The same rows stand before it, so the same rows follow.
      staged.push(replaceEqualDeep(page, { ...page, overlap: rows.at(-1) ?? null }));
      rows.push(...(page.items ?? []));
      continue;
    }
    const request = await pageFetch(chain, pages[place]!, participants);
    if (request === "aborted") return nothing({ kind: "abandoned" });
    if (request === "unreachable") return nothing({ kind: "abandoned", unreachable: place });
    participants.push(request);
    read.add(place);
    sent.set(place, countListRead());
    let answer: ListIssuesV2Page;
    try {
      answer = await api.listIssuesV2(pageRequest(address, place, rows), {
        signal: request.signal,
      });
    } catch (error) {
      return nothing(
        request.signal.aborted ? { kind: "abandoned" } : { kind: "failed", error, request }
      );
    }
    if (participants.some(({ signal }) => signal.aborted)) return nothing({ kind: "abandoned" });
    const next = answeredPage(answer, place, rows, address);
    if (next === undefined) {
      return nothing({ kind: "moved", marks: [Math.max(0, place - 1), place] });
    }
    staged.push(next);
    count(next.items, 1);
    count(page?.items, -1);
    rows.push(...(next.items ?? []));
  }
  const failed = misordered([...held.slice(0, start), ...staged], address);
  if (failed !== undefined) {
    const [earlier, later] = failed;
    // Fresh: read in this wave, after every event so far came.
    const since = listEventMark();
    let fresh = true;
    for (let place = earlier; place < pages.length; place += 1) {
      fresh &&= (sent.get(place) ?? since) > since;
    }
    return nothing({ kind: fresh ? "misordered" : "moved", marks: [earlier, later] });
  }
  const cache = client.getQueryCache();
  const gone = pages.findIndex((query) => cache.get(query.queryHash) !== query);
  if (gone !== -1) return nothing({ kind: "abandoned", unreachable: gone });
  if (pages.some((query, place) => query.state.data !== held[place])) {
    return nothing({ kind: "changed" });
  }
  notifyManager.batch(() => {
    for (const [at, page] of staged.entries()) {
      const before = held[start + at];
      const shown = before === undefined ? page : replaceEqualDeep(before, page);
      if (shown !== before) client.setQueryData(pages[start + at]!.queryKey, shown);
    }
  });
  for (const [place, mark] of sent) {
    const shown = pages[place]!.state.data;
    if (typeof shown === "object" && shown !== null) markListPageRead(shown, mark);
  }
  for (const place of [...chain.marks]) if (place >= start) chain.marks.delete(place);
  report("shown");
  for (const request of participants) request.show(pages[request.place]!.state.data as ListPage);
  return false;
}

interface IssueListPages {
  readonly items: ListIssue[];
  readonly pages: readonly (ListPage | undefined)[];
  readonly visibleProjects: readonly string[] | null;
  readonly hasMore: boolean;
  readonly loadNext: () => void;
  /** Retries the failed observed pages, keeping the pages the list holds on screen. Their wave
   *  reads each page left marked once, in chain order, from the earliest (`showNothing`). */
  readonly refetch: () => Promise<void>;
  readonly state: "loading" | "empty" | "ready" | "error";
  readonly isLoadingNext: boolean;
}

/** Each page of the chain has its own observer and event-fresh query, keyed by its place. Joining
 *  preserves the server's rows verbatim, each page's own rows after the row it overlaps: no
 *  client filter, sort, grouping, deduplication or paging is applied to them. A changed canonical
 *  address starts with its first page, including a return to a cached address. */
export function useIssueListPages(address: ListAddress): IssueListPages {
  const identity = hashKey(issuesListQueryKey(address, 0));
  const [held, setHeld] = useState({ count: 1, identity });
  if (held.identity !== identity) setHeld({ count: 1, identity });
  const count = held.identity === identity ? held.count : 1;
  // The page count last asked for, and whether a call to read the next page was refused only
  // because a held page was reading: the table asks once per count of rows held
  // (`DataTable`'s `onNearEnd`), so that call is made again once the read settles.
  const requested = useRef({ count, identity, refused: false });
  if (requested.current.identity !== identity) {
    requested.current = { count: 1, identity, refused: false };
  }
  const reads = useQueries({
    queries: Array.from({ length: count }, (_, place) => issueListPageQuery(address, place)),
  });
  const pages = reads.map((read) => read.data);
  // A failed or pending continuation leaves the earlier pages visible. No page after a gap is
  // joined: the next page is requested only after the page before it has answered.
  // Keep row-derived controls and table models stable when only observer state changes.
  const previous = useRef<{ pages: typeof pages; joined: ListIssue[] } | undefined>(undefined);
  const cached = previous.current;
  const joined =
    cached !== undefined &&
    cached.pages.length === pages.length &&
    pages.every((page, index) => page === cached.pages[index])
      ? cached.joined
      : pages.flatMap((page) => page?.items ?? []);
  if (cached?.joined !== joined) previous.current = { pages, joined };
  const first = pages[0];
  const last = pages[count - 1];
  // Every answer counts the whole filtered list. A last page with no row of its own has nothing
  // to read a next page after.
  const hasMore = last !== undefined && (last.items?.length ?? 0) > 0 && joined.length < last.total;
  const fetching = reads.some((read) => read.isFetching);
  const loadNext = useCallback(() => {
    if (!hasMore || requested.current.identity !== identity || requested.current.count !== count) {
      return;
    }
    if (fetching) {
      requested.current.refused = true;
      return;
    }
    requested.current = { count: count + 1, identity, refused: false };
    setHeld({ count: count + 1, identity });
  }, [count, fetching, hasMore, identity]);
  useEffect(() => {
    if (fetching || !requested.current.refused) return;
    requested.current.refused = false;
    loadNext();
  }, [fetching, loadNext]);
  const retry = async () => {
    await Promise.all(
      reads.filter((read) => read.isError).map((read) => read.refetch({ cancelRefetch: false }))
    );
  };
  const failed = reads.find((read) => read.isError);
  let state: IssueListPages["state"] = "ready";
  if (failed !== undefined) state = "error";
  else if (first === undefined) state = "loading";
  else if (joined.length === 0) state = "empty";
  return {
    items: joined,
    pages,
    visibleProjects: first === undefined ? [] : first.visible_projects,
    hasMore,
    loadNext,
    refetch: retry,
    state,
    isLoadingNext: count > 1 && reads[count - 1]!.isPending,
  };
}
