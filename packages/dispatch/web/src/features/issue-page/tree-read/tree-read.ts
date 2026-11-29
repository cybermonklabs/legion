import {
  type DefaultError,
  type FetchQueryOptions,
  focusManager,
  hashKey,
  matchQuery,
  type Query,
  type QueryClient,
  type QueryFilters,
  type QueryFunctionContext,
  type QueryKey,
  QueryObserver,
  queryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { type ApiError, api, isTreeCursorStale } from "../../../api/client";
import { liveFeedUp, onLiveFeedBack } from "../../../api/live-socket";
import type { Query as RouteQuery } from "../../../api/paths";
import {
  CONVERSATION_KINDS,
  conversationTreeKey,
  issueAskThreadsQuery,
  issueQuery,
  issueTreeKey,
  TREE_FILTERS,
  type TreeFilter,
} from "../../../api/queries";
import { type RefreshTarget, refreshQueries } from "../../../api/query-refresh";
import type {
  IssueDetails,
  IssueTreeNode,
  IssueTreeRead,
  IssueTreeTuple,
} from "../../../api/types";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { EVENT_FRESH } from "../../refs/reference-target";
import { parseIssuePath } from "../../refs/routes";
import { writesOf } from "../../writes/write-store";
import { createHeld, type Held } from "../held-value";
import { presetOf } from "../issue-address";
import type { TreeNode } from "../issue-tree";
import type { Preset } from "../page-words";
import { isFilter } from "../presets";
import { nextTreeCursor, olderCommentsBefore } from "./comment-positions";
import { holdIndexedDecisions } from "./indexed-refresh";
import {
  blocksOfRole,
  compareCommentPositions,
  mergeCommentPage,
  mergeTreePages,
  nodeIdsIn,
  nodesRemaining,
  type TreeBlock,
} from "./tree-nodes";

/**
 * The issue's tree read (`GET /api/v1/issues/{key}/tree`), which the model serves: the one file
 * of the issue page that names the route. Every other file reads the answer through the names
 * below, which are the generated contract's (`IssueTreeRead`, `IssueTreeNode`, `IssueTreeTuple`).
 */
export type TreeAnswer = IssueTreeRead;
/** A node of the answer, with what the author of a comment or a message did to it, as the
 *  contract's node declares it: when they last edited it (`edited_at`), and when and by whom they
 *  deleted it (`deleted_at`, `deleted_by`), each absent where it is none. The read answers these
 *  marks on a post's node, with no text for a deleted post, and a correction event writes them
 *  into every answer the cache holds (`api/corrected-post.ts`). The page reads a comment's marks
 *  from its node alone (`decision-review.ts`' `treeComments`). */
export type TreeAnswerNode = IssueTreeNode;
export type TreeTuple = IssueTreeTuple;

/** One view's key: under the tree's (`issueTreeKey`), so every event of the issue that names the
 *  tree's key reaches it too: each one but those `event-refresh.ts`' `ownerTargets` lists at its
 *  guard. */
export function viewKey(
  key: string,
  filter: TreeFilter
): readonly ["issue-tree", string, TreeFilter] {
  return [...issueTreeKey(key), filter] as const;
}

/** Resets every view of issue `key` the cache holds (`resetQueries`) for a load of the issue
 *  (`ViewReadProvider`), so a view a past load held is gone and each is read once: the open one at
 *  the load, at once, whether a write of the issue is out or not, and another when its filter is
 *  next on. After a load the view is a load's first read. `subscribeTreeFreshness`
 *  resets none: it refreshes each held view through `refreshQueries`, and the view keeps what it
 *  draws until its new answer lands. */
export function resetViews(queryClient: QueryClient, key: string): void {
  for (const filter of TREE_FILTERS) {
    const queryKey = viewKey(key, filter);
    const view = queryClient.getQueryCache().find({ exact: true, queryKey });
    if (view === undefined) continue;
    treePagesOf.delete(view);
    staleRestartsOf.delete(view);
    staleRestarting.delete(view);
    void queryClient.resetQueries({ exact: true, queryKey });
  }
}

/** The page's two outlines (R1, R10): Conversation, which draws Conversation's read - the tree
 *  read with `kind` repeated for `CONVERSATION_KINDS` - and Graph, which draws the tree read with
 *  no view. Each outline's read stands under a key of its own, both under the tree's
 *  (`issueTreeKey`), so every event of the issue that names the tree's key reaches both: each one
 *  but those `event-refresh.ts`' `ownerTargets` lists at its guard. */
type Outline = "conversation" | "graph";

/** The tree route's query as the page writes it: the route's own (`view`, `kind`, `v`, `cursor`,
 *  `comments_before`). `routeUrl` writes a list as one `kind=` per value (`paths.ts`'
 *  `pathWithQuery`). */
type TreeQuery = RouteQuery<"/api/v1/issues/{key}/tree", "get">;

/** What each outline's read asks the route for, beside a page's `cursor` or `comments_before`.
 *  Listed in the order the tree's subscription asks for them (`subscribeTreeFreshness`). */
const OUTLINE_QUERIES: Readonly<Record<Outline, TreeQuery>> = {
  graph: {},
  conversation: { kind: [...CONVERSATION_KINDS] },
};

/** The key an outline's answer stands under for issue `key`: Graph's is the tree's own key,
 *  Conversation's its own under it. A case for each outline and no default, so an outline added
 *  to `Outline` has no key until it is given one here, and each key is written by its own name,
 *  which the census of query keys reads (`api/corrected-post-families.test.ts`). */
const outlineKey = (outline: Outline, key: string): QueryKey => {
  switch (outline) {
    case "graph":
      return issueTreeKey(key);
    case "conversation":
      return conversationTreeKey(key);
  }
};

/** How far back the older comment pages the reader loaded into an outline read reach, by the
 *  read's query: the `comments_before` its answer held once the last of them was merged, or null
 *  where no older comment remained. A read with no older page loaded has none. The mark is the
 *  query's, not its answer's: the cache keeps a copy of each answer it is given (TanStack's
 *  structural sharing), so a read made again finds it, and reads as far back again (`readTree`).
 *  Held as plain objects, as `heldByWrites` is. */
const commentPagesOf = new WeakMap<object, { readonly reached: string | null }>();

/** How far into its walk a tree read, Conversation's read or a view's has read, by the read's
 *  query, as its last read or the reader's last press of its next page left it
 *  (`readNextTreePage`): how many pages it read (`pages`), how many nodes of the walk they held
 *  (`walked`), and each cursor it asked for (`cursors`). A read made again reads as far
 *  (`readTree`), and a press fails on a cursor the walk asked for already. The mark is the
 *  query's, as `commentPagesOf`'s is, and a load's reset of a view clears it (`resetViews`). */
const treePagesOf = new WeakMap<
  object,
  { readonly cursors: ReadonlySet<string>; readonly pages: number; readonly walked: number }
>();

/** How many times one read of a tree query - an outline's or a view's - has started again from
 *  its first page after a later page answered `409 TREE_CURSOR_STALE`, shared by `readTree`'s
 *  walk and `readNextTreePage`'s stale branch, by the read's query (held as plain objects, as
 *  `treePagesOf` is). Cleared when a later page merges (`readNextTreePage`), when a read from
 *  the first page begins that was not started for a stale page (`readTree`: a first load, the
 *  reader's Retry, an event or write refresh), and when a load resets a view (`resetViews`). */
const staleRestartsOf = new WeakMap<object, number>();

/** Tree queries whose next `readTree` was started by `readNextTreePage`'s stale branch, so
 *  `readTree` carries on that read's `staleRestartsOf` count rather than clearing it as a new
 *  read from the first page. */
const staleRestarting = new WeakSet<object>();

// Without a bound, a document changing under a long read, or a wrong stale answer, loops the read;
// shared across `readTree`'s walk and `readNextTreePage`'s stale branch for one read.
const TREE_READ_RESTARTS = 3;

/**
 * The pages of the tree read, of Conversation's read or of one view, the page holds: on a load
 * the first page alone, which holds the newest comment page (R15), and no next page. A next page
 * is read only where the reader presses the control for the rest or an address names a node no
 * page read yet holds (`readNextTreePage`), and the answer names the page after the last one read
 * while one remains (`mergeTreePages`). A read made again - a refetch, a retry, a write's re-read
 * (R6) - starts from the first page, since a cursor names a place in the walk as it stood when the
 * page that gave it was answered, and where the reader had loaded more than the first it reads the
 * next pages until it holds as many nodes of the walk as those pages held (`treePagesOf`), so no
 * row they had loaded leaves; it looks at that mark again after each page, so a page the reader's
 * press merged while this read was out is read too. An outline read then reads again the older
 * comment pages its answer had loaded (`withLoadedComments`). A page that names a cursor the read
 * has asked for already fails the read with an error that names it (`nextCursorOf`): the server
 * named one page twice, so the pages past it are missing. A later page refused `409
 * TREE_CURSOR_STALE` (`isTreeCursorStale`) - the documents the first page opened changed since -
 * starts the walk again from the first page, and none of the pages read before it is kept
 * (`readWalk`); one read starts again at most `TREE_READ_RESTARTS` times across `readTree`'s walk
 * and `readNextTreePage`'s stale branch (`staleRestartsOf`), and the next such refusal refuses the
 * read with the server's own error, so the page's Retry reads it again from the first page. A read
 * begun here that was not started for a stale page (`staleRestarting`) clears that count, so
 * TanStack's retry, which would begin one, never runs a read refused so (`isRetryableQueryError`
 * answers false for it). A page that fails otherwise fails the read too. A failure of the tree
 * read with no answer held - or a `409 TREE_CURSOR_STALE` refusal after `TREE_READ_RESTARTS`
 * restarts, even over a held answer (`useTreeRead`'s `failed`) - draws the outline's failed-read
 * line and its Retry, and a view's failure with no answer held leaves its filter drawn off the
 * tree (`presets.ts`' `presetView`); over a held answer the page keeps that answer, as TanStack
 * keeps a query's data through a failed refetch. A read TanStack gives up (`signal`: a reset, the
 * last observer gone) ends its page in flight and asks for no next one. It waits for nothing
 * before its first page: what holds a refresh back while a write of the issue is out is the
 * query's `enabled` (`TREE_FRESH`), so a read that is begun is sent.
 */
async function readTree(
  key: string,
  query: TreeQuery,
  { client, queryKey, signal }: Pick<QueryFunctionContext, "client" | "queryKey" | "signal">
): Promise<TreeAnswer> {
  const held = client.getQueryCache().find({ exact: true, queryKey });
  const fromStale = held !== undefined && staleRestarting.delete(held);
  if (held !== undefined && !fromStale) staleRestartsOf.delete(held);
  let restarts = held === undefined ? 0 : (staleRestartsOf.get(held) ?? 0);
  let walk = await readWalk(key, query, held, signal);
  while ("stale" in walk) {
    if (restarts >= TREE_READ_RESTARTS) throw walk.stale;
    restarts += 1;
    if (held !== undefined) staleRestartsOf.set(held, restarts);
    walk = await readWalk(key, query, held, signal);
  }
  const { asked, pages, walked } = walk;
  if (held !== undefined) treePagesOf.set(held, { cursors: asked, pages: pages.length, walked });
  const merged = mergeTreePages(pages);
  return query.view === undefined
    ? withLoadedComments(key, query, merged, { client, queryKey, signal })
    : merged;
}

/** The pages one walk of a tree read reads (`readWalk`): the cursors it asked for, the pages
 *  from the first, and how many nodes of the walk they held. */
interface TreeWalk {
  readonly asked: ReadonlySet<string>;
  readonly pages: readonly [TreeAnswer, ...TreeAnswer[]];
  readonly walked: number;
}

/** One walk of `readTree` from the first page: that page, and the next pages until they hold as
 *  many nodes of the walk as the pages the read had loaded (`treePagesOf` of `held`). Where a
 *  later page was refused `409 TREE_CURSOR_STALE` (`isTreeCursorStale`), it answers that refusal
 *  (`stale`): the page's cursor names the walk as it stood before the documents changed, so the
 *  read starts again from the first page. Any other failure fails the walk. */
async function readWalk(
  key: string,
  query: TreeQuery,
  held: Query | undefined,
  signal: AbortSignal
): Promise<TreeWalk | { readonly stale: ApiError }> {
  const first = await api.getIssueTree(key, query, { signal });
  const pages: [TreeAnswer, ...TreeAnswer[]] = [first];
  const asked = new Set<string>();
  let walked = first.nodes?.length ?? 0;
  let cursor = nextCursorOf(key, query, first, asked);
  for (;;) {
    const loaded = held === undefined ? undefined : treePagesOf.get(held);
    if (cursor === undefined || loaded === undefined || loaded.pages < 2) break;
    if (walked >= loaded.walked) break;
    asked.add(cursor);
    signal.throwIfAborted();
    let page: TreeAnswer;
    try {
      page = await api.getIssueTree(key, { ...query, cursor }, { signal });
    } catch (error) {
      if (isTreeCursorStale(error)) return { stale: error };
      throw error;
    }
    pages.push(page);
    walked += page.nodes?.length ?? 0;
    cursor = nextCursorOf(key, query, page, asked);
  }
  return { asked, pages, walked };
}

/** The cursor of the page after `page` (`nextTreeCursor`), which the read asks for next: one the
 *  read has asked for already (`asked`) fails it, naming the cursor, since the pages past it are
 *  missing and asking again would read without end. */
function nextCursorOf(
  key: string,
  query: TreeQuery,
  page: TreeAnswer,
  asked: ReadonlySet<string>
): string | undefined {
  const cursor = nextTreeCursor(page);
  if (cursor !== undefined && asked.has(cursor)) {
    throw new Error(
      `${readName(key, query)} named the cursor "${cursor}" twice, so the pages after it are missing.`
    );
  }
  return cursor;
}

/** The read `query` asks for, as its failure names it. */
function readName(key: string, query: TreeQuery): string {
  if (query.view !== undefined) return `The ${query.view} view of ${key}`;
  return query.kind === undefined ? `The tree read of ${key}` : `Conversation's read of ${key}`;
}

/**
 * `answer`, an outline read's first pages read again, with each older comment page the reader had
 * loaded into its query (`commentPagesOf`) read again too (R6, R15): from the new answer's own
 * `comments_before`, page by page, until it reaches as far back as those pages did, or, where they
 * held every older comment, until none remains. So a refetch after a write keeps every older
 * comment the reader had loaded. It looks at the mark again after each page, so a page the
 * reader's press merged while this read was out is read too. A position the walk has read already
 * fails the read, naming it, as a cursor named twice does. A query with no older page loaded
 * reads none: the page reads an older page only where the reader asked for one, or, once the page
 * has drawn, where a reader names what one may hold (`useReadUnloadedPages`).
 */
async function withLoadedComments(
  key: string,
  query: TreeQuery,
  answer: TreeAnswer,
  { client, queryKey, signal }: Pick<QueryFunctionContext, "client" | "queryKey" | "signal">
): Promise<TreeAnswer> {
  const held = client.getQueryCache().find({ exact: true, queryKey });
  let merged = answer;
  const asked = new Set<string>();
  for (;;) {
    const loaded = held === undefined ? undefined : commentPagesOf.get(held);
    const before = olderCommentsBefore(merged);
    if (loaded === undefined || before === undefined) break;
    if (loaded.reached !== null && compareCommentPositions(before, loaded.reached) <= 0) break;
    if (asked.has(before)) {
      throw new Error(
        `${readName(key, query)} named the comment page "${before}" twice, so the older comments are missing.`
      );
    }
    asked.add(before);
    signal.throwIfAborted();
    const page = await api.getIssueTree(key, { ...query, comments_before: before }, { signal });
    merged = mergeCommentPage(merged, page);
  }
  if (held !== undefined && merged !== answer) {
    commentPagesOf.set(held, { reached: olderCommentsBefore(merged) ?? null });
  }
  return merged;
}

/** Whether a new observer of the tree or of a view may read it (`TREE_FRESH`): where its last
 *  read was not refused, or where something asked for it again since that refusal - an event of
 *  the issue, a refresh of every query, the page's subscription - which marked it stale. The
 *  subscription marks each refused read valid as it is refused (`subscribeTreeFreshness`), so a
 *  refused read is stale only once it is asked for again. It takes the query by its state, so the
 *  tree's query and each view's, each typed by its own answer, take the one predicate. */
function mayReadOnMount(query: Pick<Query, "state">): boolean {
  return query.state.status !== "error" || query.state.isInvalidated;
}

/** The tree and view queries a write of their issue holds, from the first such write going out
 *  to the last settling, as the page's subscription records them (`subscribeTreeFreshness`). Held
 *  as plain objects, since each query is typed by its own key and answer. */
const heldByWrites = new WeakSet<object>();

/** Whether TanStack may read the tree or a view of its own accord or for a refresh (`TREE_FRESH`'s
 *  `enabled`): always for a read that holds neither an answer nor a refusal yet - a first load, a
 *  view's first filter press, one a load reset (`resetViews`) - and for any other only while no
 *  write of its issue holds it (`heldByWrites`), since a read sent then reads a tree Dispatch may
 *  not have changed yet. A disabled query is no query of a refresh: the app's client refetches
 *  none (`api/query-client.ts`), the refresh scheduler only marks it stale
 *  (`api/query-refresh.ts`) and a new observer reads none of it, so nothing is sent while the
 *  write is out, and the subscription reads what was asked for once the last write settles. The
 *  reader's Retry is an observer's `refetch`, which TanStack sends whatever `enabled` says. */
function mayReadNow(query: Pick<Query, "state">): boolean {
  if (!heldByWrites.has(query)) return true;
  return query.state.status === "pending";
}

/** How the tree read and its views are kept fresh: as `EVENT_FRESH`, except that none of
 *  TanStack's own reads asks again for a read Dispatch refused, and none is sent for a refresh
 *  while a write of the issue holds it (`mayReadNow`). A refused read, whether it holds an answer
 *  or not, stays refused until the reader's Retry, an event of the issue that names the tree's
 *  key - each one but those `event-refresh.ts`' `ownerTargets` lists at its guard - the live feed
 *  coming back, or a window focus while the feed is down: the page's one subscription asks for it
 *  on the last two (`subscribeTreeFreshness`). So no window focus reads one of TanStack's own
 *  accord, nor does the browser saying the network is back, which it may say while the feed never
 *  went; and a new
 *  observer - a slot drawn, a surface opened, a filter pressed, the reader coming back to the
 *  issue - reads a refused one only where it was asked for again since its refusal
 *  (`mayReadOnMount`, as both `retryOnMount`, for a read that holds no answer, and
 *  `refetchOnMount`, for one that holds an answer). The views are owed besides at each load of
 *  the issue, answered or refused: a load resets them (`resetViews`), so each is read once, the
 *  open one at the load, at once, with a write of the issue out or none, and another when its
 *  filter is next on. A read that holds an answer which a write or an event marked stale while
 *  nothing observed it is read when something next observes it, and a read never made is made. */
const TREE_FRESH = {
  ...EVENT_FRESH,
  enabled: mayReadNow,
  refetchOnMount: mayReadOnMount,
  refetchOnReconnect: false,
  refetchOnWindowFocus: false,
  retryOnMount: mayReadOnMount,
} as const;

/** The read of `outline`, one query over the pages read (`readTree`), under its key
 *  (`outlineKey`): Graph's under the tree's own key (`issueTreeQuery`), Conversation's under
 *  its own (`conversationTreeKey`), the kinds it names the last member of its key, in their one
 *  order, so its key is the same in every load. Both are kept fresh as the tree read is
 *  (`TREE_FRESH`, `subscribeTreeFreshness`). */
export const outlineQuery = (key: string, outline: Outline) =>
  queryOptions({
    ...TREE_FRESH,
    queryKey: outlineKey(outline, key),
    queryFn: (context) => readTree(key, OUTLINE_QUERIES[outline], context),
  });

/** The issue's whole tree: Graph's read, with no view. */
export const issueTreeQuery = (key: string) => outlineQuery(key, "graph");

function viewRouteQuery(view: TreeFilter, version: number | undefined): TreeQuery {
  return version === undefined ? { view } : { view, v: version };
}

/** One view of the issue's tree, one query over the pages read (`readTree`). A plain query rather
 *  than one per page, so an observer that is never enabled can watch a view a slot read. A filter
 *  turned on (`ViewReadProvider`) reads its view as any new observer of the tree's reads does
 *  (`TREE_FRESH`): where the view was never read, where a write or an event marked its answer
 *  stale, and, where its read was refused, only where it was asked for again since. A filter
 *  turned off and on again asks for nothing, so it reads a refused view no more. A read at a
 *  `version` asks for the view at that version (`v`) on each page it reads, and is a read of its
 *  own: its key is the view's with `{ v: version }` after it, still under the tree's, so every
 *  event of the issue reaches it, while the read at none sends no `v` and keeps the view's key
 *  (`viewKey`). */
export const viewQuery = (key: string, filter: TreeFilter, version?: number) =>
  queryOptions({
    ...TREE_FRESH,
    queryKey:
      version === undefined
        ? viewKey(key, filter)
        : ([...viewKey(key, filter), { v: version }] as const),
    queryFn: (context) => readTree(key, viewRouteQuery(filter, version), context),
  });

/** Which outline read a load of `preset` holds (R1, R4, R13): Graph's in Graph (R10),
 *  Conversation's in Conversation and beside each filter, where the Contents list reads it, and
 *  neither in any other view: Dashboard, Threads and Documents, which their own parts add to the
 *  row, hold none and need no line here. */
export function outlineOf(preset: Preset): Outline | undefined {
  if (preset === "graph") return "graph";
  return preset === "conversation" || isFilter(preset) ? "conversation" : undefined;
}

/**
 * Whether the plan's tasks are still to be read under `preset`: Conversation's read, and the read
 * beside each filter, holds no plan task, so there they are Plan's view read's, which a load of
 * Conversation or of a filter sends with the page (`ViewReadProvider`'s `sentWithLoad`), and the
 * issue's node holds it (`TreeNode.views`) once it has answered. Until then a count of the plan's
 * tasks would read 0 for what the page has not read yet. Graph's read holds them.
 */
export function planTasksOut(root: Pick<TreeNode, "views">, preset: Preset): boolean {
  return outlineOf(preset) === "conversation" && root.views?.plan === undefined;
}

/**
 * Which outline read the page holds, as the view of the address the router is at chooses it
 * (`outlineOf`). Every reader of the outline - the model (`useIssueTree`), the header's count,
 * the view row's counts, the Contents list, the stage's views, the refused read's line
 * (`TreeReadFailed`) - reads the address itself (`useOutlineChoice`) and so the one read it
 * holds, and a load sends that read once and no other. No provider stands around the slots for
 * it: the one thing the readers share, whether Conversation's read is sent on Spec, is the query
 * cache's (`outlineBegun`).
 */
interface OutlineChoice {
  /** The filter on where it reads a view of the tree, whose view read holds that role's blocks
   *  (`TreeRead.blocksOf`); undefined in every other view. */
  readonly filter: TreeFilter | undefined;
  /** The outline whose read the page holds, or undefined where the view the address draws holds
   *  neither. */
  readonly outline: Outline | undefined;
  /** Whether a reader sends that read with the load: Graph's in Graph, and Conversation's in
   *  every view that holds it but Spec, whose own view read holds the memo and the statements the
   *  view draws. On Spec the stage sends it from 1024 px up, where the Contents pane beside the
   *  view reads it (`ViewReadProvider`), and the Outline sheet below as it opens
   *  (`useStartOutlineRead`); each reader watches it, sending nothing, until one of them has. */
  readonly sends: boolean;
}

/** The outline read of the address the router is at (`OutlineChoice`): a route the issue page
 *  does not read (`parseIssuePath`) is the page with no filter on. */
function useOutlineChoice(): OutlineChoice {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const preset = route === undefined ? "conversation" : presetOf(route);
  const outline = outlineOf(preset);
  return {
    filter: TREE_FILTERS.find((filter) => filter === preset),
    outline,
    sends: outline === "graph" || (outline === "conversation" && preset !== "spec"),
  };
}

/** Whether an outline read has been sent: it is out, or it has answered or been refused since
 *  the cache made it. A reader that does not send the read itself (`OutlineChoice.sends`) takes
 *  it from then on as a reader that does. */
function outlineBegun(query: Pick<Query, "state">): boolean {
  return query.state.status !== "pending" || query.state.fetchStatus !== "idle";
}

/** The outline read `choice` holds, as a reader observes it: sent where `choice` sends it, and
 *  else watched until something sent it (`outlineBegun`); Conversation's read, watched and never
 *  sent, where the view the address draws holds neither. */
function observedOutline(key: string, { outline, sends }: OutlineChoice) {
  return {
    ...outlineQuery(key, outline ?? "conversation"),
    enabled: (query: Pick<Query, "state">) =>
      outline !== undefined && (sends || outlineBegun(query)) && mayReadNow(query),
  };
}

function useOutlineRead(key: string) {
  const choice = useOutlineChoice();
  return { choice, read: useQuery(observedOutline(key, choice)) };
}

/** Sends Conversation's read of issue `key` where nothing has sent it (`outlineBegun`), and
 *  nothing where the cache holds it sent, so a load reads it once (R13): what the Outline sheet
 *  calls as it opens, which on Spec below 1024 px is the first reader that sends it, and what the
 *  stage calls on Spec from 1024 px up (`ViewReadProvider`). */
export function useStartOutlineRead(key: string): () => void {
  const queryClient = useQueryClient();
  return useCallback(() => {
    const options = outlineQuery(key, "conversation");
    const held = queryClient.getQueryCache().find({ exact: true, queryKey: options.queryKey });
    if (held === undefined || !outlineBegun(held)) void queryClient.prefetchQuery(options);
  }, [key, queryClient]);
}

/**
 * Sends, from the handler of a press on the view control of `preset` (`IssuePresets.tsx`), the
 * reads of issue `key` that view's rows are drawn from - the outline read it holds where its
 * readers send it (`OutlineChoice.sends`: Graph's in Graph, Conversation's in Conversation and in
 * each filter but Spec), and the filter's own view read - each before the commit that turns the
 * view on (R2: the press sends the read, and the page shows that it took the act in that commit).
 * Its readers sent each only as they subscribed, after that commit.
 *
 * It sends exactly what those readers' first look sends, by the tree's own rule (`TREE_FRESH`), so
 * a press sends no request the page would not: nothing where a read is out already, nor where it
 * holds an answer no one has asked for again, nor where it was refused and no one has asked for
 * it since (`mayReadOnMount`), nor while a write of the issue holds it (`mayReadNow`). A read the
 * cache holds no state of, or one a load reset (`resetViews`), is sent. The readers then find it
 * out, and send nothing of their own. Answers the reads it sent: a press waits on those of them
 * still out with no answer held before it draws the view (`view-press.tsx`), and on no read the
 * load sent, which the view draws itself as loading while it is out.
 */
export function startPressedViewRead(
  queryClient: QueryClient,
  key: string,
  preset: Preset
): readonly Query[] {
  const outline = outlineOf(preset);
  const filter = TREE_FILTERS.find((one) => one === preset);
  const decisions =
    preset === "decisions"
      ? queryClient
          .getQueryCache()
          .find({ exact: true, queryKey: issueDecisionsQuery(key, true).queryKey })
      : undefined;
  return [
    outline !== undefined && preset !== "spec"
      ? sendAsReadersWould(queryClient, outlineQuery(key, outline))
      : undefined,
    filter === undefined ? undefined : sendAsReadersWould(queryClient, viewQuery(key, filter)),
    decisions !== undefined && readOut(decisions) ? decisions : undefined,
  ].filter((sent) => sent !== undefined);
}

/** Whether `query` is out with no answer held. */
export function readOut(query: Pick<Query, "state">): boolean {
  return query.state.data === undefined && query.state.fetchStatus === "fetching";
}

/**
 * Sends `read` where a new observer of it would send it by the tree's rule (`TREE_FRESH`): the
 * cache holds no state of it, or it is not out, no write of the issue holds it, and it is not
 * begun or is stale where it may be read on a mount (`startPressedViewRead`).
 *
 * The read is held by an observer of its own, which reads nothing, until it settles. TanStack
 * gives up a read in flight whose last observer leaves, where its function took the read's signal,
 * as `readTree` does: the press's commit takes the view it left off the page, and a reader there
 * that watched this read - Conversation's body watches Graph's - was its last observer for that
 * moment, before the view's readers subscribe after the commit. Given up, the read was sent a
 * second time by those readers. Held, it goes on whatever leaves, and a press on another view
 * before it answers keeps its answer for its view. Answers the read's query where it sent it.
 */
function sendAsReadersWould<TKey extends QueryKey>(
  queryClient: QueryClient,
  read: FetchQueryOptions<TreeAnswer, DefaultError, TreeAnswer, TKey>
): Query | undefined {
  const held = queryClient.getQueryCache().find({ exact: true, queryKey: read.queryKey });
  const sends =
    held === undefined ||
    (held.state.fetchStatus === "idle" &&
      mayReadNow(held) &&
      (!outlineBegun(held) || (held.isStale() && mayReadOnMount(held))));
  if (!sends) return held !== undefined && readOut(held) ? held : undefined;
  const sent = queryClient.prefetchQuery(read);
  const release = new QueryObserver(queryClient, { ...read, enabled: false }).subscribe(() => {});
  void sent.finally(release);
  return queryClient.getQueryCache().find({ exact: true, queryKey: read.queryKey });
}

/** One role's blocks from the read that holds them (`TreeRead.blocksOf`), answered as the blocks
 *  read of that role's document answered them (`artifactBlocksQuery`), less the members no caller
 *  reads (`TreeBlock`). The state is that read's own; whether that read runs is read apart, by
 *  the views that draw it (`useBlocksRunning`). */
export interface TreeBlocksRead {
  readonly data: TreeBlock[] | undefined;
  readonly errorUpdateCount: number;
  readonly isError: boolean;
  readonly refetch: () => Promise<unknown>;
}

/** The tree read, and how far it has got. */
export interface TreeRead {
  /** The cache key of the outline answer. Tree construction watches this answer separately
   *  from its React observers, so it can be scheduled directly when a read changes. */
  readonly queryKey: QueryKey;
  /** The pages read merged: the first, from the load on, and each next page the reader's press
   *  or an address read since (`readNextTreePage`). */
  readonly answer: TreeAnswer | undefined;
  /** Whether the read holds an answer, which is what a view that draws from the blocks it holds
   *  waits on: from the moment its first page holds data. A refetch that fails over an answer
   *  already held keeps it held - TanStack keeps a query's data through a failed refetch - so the
   *  view keeps the text it drew, which waiting on `blocksRead` would blank, since that failure
   *  turns it false. Both are false before the first answer and after a first read that fails. */
  readonly blocksHeld: boolean;
  /** Whether the read answered each page it read with success. A read that fails, a first one or a
   *  refetch, turns it false, even where an answer is still held. It is what a view reads that
   *  must tell "not read yet" from "holds none": until it is true a typed block - the spec's
   *  summary among them, which the head waits on before it says a spec has none
   *  (`IssueThreeThings.tsx`) - may be missing because it has not arrived rather than because
   *  the issue holds none. A view that draws from the blocks it holds reads `blocksHeld`
   *  instead. */
  readonly blocksRead: boolean;
  /** The typed blocks of the document that plays `role` (`blocksOfRole`), so a view reads its
   *  blocks here and costs no request of its own; the same value for a role until the answer or
   *  the read's state changes. */
  readonly blocksOf: (role: TreeFilter) => TreeBlocksRead;
  /** Whether the read was refused with no answer held, its retries spent, and holds none yet:
   *  from that refusal until a read answers, the reads asked again in between included, whoever
   *  asked them - the reader's Retry, an event, the live feed coming back, a focus while the
   *  feed is down. TanStack puts a query that holds no answer back to `pending` while it is read
   *  again, so this reads its count of refusals instead, which only a reset of the query clears.
   *  Also true where the read stands refused with `409 TREE_CURSOR_STALE` after
   *  `TREE_READ_RESTARTS` restarts, even over a held answer, so the outline draws its failed-read
   *  line and Retry to read again from the first page; any other refetch that fails over a held
   *  answer is no such failure, since the page still draws what it holds. */
  readonly failed: boolean;
  /** The filter whose view answer supplies the active role's blocks. */
  readonly filter: TreeFilter | undefined;
  /** Whether the read holds no answer and has not settled since its last read began: its first
   *  read is out, or a read asked again after a refusal is, while `failed` holds too. It is what
   *  holds back a read that waits on every other read of the page, as the batched name read does
   *  (`useIssueTree`). */
  readonly pending: boolean;
  /** Reads the tree again from the first page, as far as the pages loaded reach: what a Retry of a
   *  failed read asks. */
  readonly refetch: () => Promise<unknown>;
}

/**
 * The outline read the page holds (`OutlineChoice`) alone, for the issue page's model
 * (`useIssueTree`) and for a surface that needs the blocks of a role document, or how the read
 * stands, and none of the model's other reads. Each value it answers keeps its identity while the
 * read's answer and state stand, so a caller's memo built on one is not built again on every
 * render; a role's blocks are made the first time a caller asks for them, so a caller that reads
 * none costs none.
 *
 * A role's blocks come from the read that holds them (R5): under that role's filter its view
 * read, which `ViewReadProvider` sends and this watches without sending; in Graph Graph's read;
 * and elsewhere the outline read, which holds the memo, the criteria and the statements. A read
 * nothing has sent - Conversation's on Spec below 1024 px until the Outline sheet opens - is not
 * pending: nothing is out, and the reads that wait on every read of the page do not wait on it.
 */
export function useTreeRead(issue: IssueDetails): TreeRead {
  const { choice, read } = useOutlineRead(issue.key);
  const { filter } = choice;
  const {
    data: answer,
    error,
    errorUpdateCount,
    fetchStatus,
    isError,
    isPending,
    isSuccess,
    refetch,
  } = read;
  const sent = choice.outline !== undefined && (choice.sends || fetchStatus !== "idle");
  const queryKey = useMemo(
    () => outlineKey(choice.outline ?? "conversation", issue.key),
    [choice.outline, issue.key]
  );
  const view = useQuery({ ...viewQuery(issue.key, filter ?? TREE_FILTERS[0]), enabled: false });
  const viewAnswer = filter === undefined ? undefined : view.data;
  const blocks = useMemo(
    () => byRole((role) => blocksOfRole(role === filter ? viewAnswer : answer, role, issue)),
    [answer, filter, issue, viewAnswer]
  );
  const viewErrors = filter === undefined ? 0 : view.errorUpdateCount;
  const viewRefused = filter !== undefined && view.isError;
  const viewRefetch = view.refetch;
  const blocksOf = useMemo(
    () =>
      byRole(
        (role): TreeBlocksRead =>
          role === filter
            ? {
                data: blocks(role),
                errorUpdateCount: viewErrors,
                isError: viewRefused,
                refetch: viewRefetch,
              }
            : { data: blocks(role), errorUpdateCount, isError, refetch }
      ),
    [blocks, errorUpdateCount, filter, isError, refetch, viewErrors, viewRefetch, viewRefused]
  );
  const staleRefused = isError && isTreeCursorStale(error);
  return useMemo(
    () => ({
      answer,
      blocksHeld: answer !== undefined,
      blocksRead: isSuccess,
      blocksOf,
      failed: (answer === undefined && errorUpdateCount > 0) || staleRefused,
      filter,
      pending: sent && isPending,
      queryKey,
      refetch,
    }),
    [
      answer,
      blocksOf,
      errorUpdateCount,
      filter,
      isPending,
      isSuccess,
      queryKey,
      refetch,
      sent,
      staleRefused,
    ]
  );
}

/** Whether the read that holds `role`'s blocks of issue `key` runs (TanStack Query's
 *  `isFetching`): its first read, a refresh, or a Retry. That read is the one `useTreeRead`'s
 *  `blocksOf` takes them from: under `role`'s own filter its view read, and else the outline read
 *  the page holds (`OutlineChoice`). Observers of their own beside `useTreeRead`'s, which reads
 *  none of it, so a reader of the tree is drawn again as each read of it starts and ends only
 *  where it reads this: a view that draws a failed read's Retry busy while it runs, and asks
 *  nothing more of it meanwhile. Neither sends anything the page would not: the view is watched
 *  and never sent, as `useTreeRead` watches it. */
export function useBlocksRunning(key: string, role: TreeFilter): boolean {
  const { choice, read } = useOutlineRead(key);
  const view = useQuery({ ...viewQuery(key, choice.filter ?? TREE_FILTERS[0]), enabled: false });
  return role === choice.filter ? view.isFetching : read.isFetching;
}

/** Whether the outline read the page holds answers older comments it has not read
 *  (`OlderComments.remain`), and how to read the next page of them. */
export interface OlderComments {
  /** Reads the next older page into the outline read's answer (`readOlderComments`): one
   *  request however often it is asked while that page is out, answering the ids the tree draws
   *  the nodes of the page it merged by, and undefined where it merged none. */
  readonly read: () => Promise<ReadonlySet<string> | undefined>;
  /** Whether older comments remain: the read's answer names where the next older page starts
   *  (`comments_before`). */
  readonly remain: boolean;
}

/** The older comments of the outline read the page holds (R15), for the two controls that read
 *  them: the one above the outline's first row under the issue, and the one at the foot of the
 *  Contents list. Neither reads anything until it is pressed. */
export function useOlderComments(issue: IssueDetails): OlderComments {
  const queryClient = useQueryClient();
  const {
    choice,
    read: { data: answer },
  } = useOutlineRead(issue.key);
  const outline = choice.outline;
  const remain =
    outline !== undefined && answer !== undefined && olderCommentsBefore(answer) !== undefined;
  const read = useCallback(
    () =>
      outline === undefined
        ? Promise.resolve(undefined)
        : readOlderComments(queryClient, issue.key, outline),
    [issue.key, outline, queryClient]
  );
  return useMemo(() => ({ read, remain }), [read, remain]);
}

/** The older comment pages out, by client, each by its query and the position it reads from
 *  (`readOlderComments`). */
const commentPagesOut = new WeakMap<
  QueryClient,
  Map<string, Promise<ReadonlySet<string> | undefined>>
>();

/** Starts a page read only if that client has no matching read out; a press that joins one gets
 *  its answer. */
function joinedPage<Answer>(
  pagesOut: WeakMap<QueryClient, Map<string, Promise<Answer>>>,
  client: QueryClient,
  page: string,
  readPage: () => Promise<Answer>
): Promise<Answer> {
  let pages = pagesOut.get(client);
  if (pages === undefined) {
    pages = new Map();
    pagesOut.set(client, pages);
  }
  const reading = pages.get(page);
  if (reading !== undefined) return reading;
  const read = readPage().finally(() => pages.delete(page));
  pages.set(page, read);
  return read;
}

function writeKeepingStale(
  client: QueryClient,
  query: Pick<Query, "state">,
  queryKey: QueryKey,
  answer: TreeAnswer
): void {
  const stale = query.state.isInvalidated;
  client.setQueryData(queryKey, answer);
  if (stale) void client.invalidateQueries({ exact: true, queryKey, refetchType: "none" });
}

/**
 * Reads the next older comment page of `outline`'s read of issue `key` (R15), one request with
 * `?comments_before=` the answer the cache holds names (`comments_before`), no view and no cursor,
 * beside the kinds Conversation's read names, and merges it into that answer in the cache, where
 * the read's order puts each node (`mergeCommentPage`). A press while that page is out joins it,
 * and one after it merged reads the next, so each page is read once whichever control or reader
 * asks for it (`useReadUnloadedPages`). Where the cache holds no answer, or one with no older
 * comment, it reads nothing. A page that
 * lands once the answer has moved on - a read made again from the first page, which reads again
 * each page the reader had loaded (`withLoadedComments`) - is not merged into it. The merge writes
 * the answer by `setQueryData`, which the tree's subscription takes as no write of the issue: it
 * reacts to a read, an invalidation, a reset and a refusal (`subscribeTreeFreshness`). A query an
 * event or a write had marked stale stays marked, so the read it owes is still made. A refused
 * page leaves the answer as it was, and the press may be made again. It answers the ids the
 * page's tree draws the nodes the merged page brought by (`nodesBrought`), and undefined where it
 * merged no page: where it read nothing, and where the page it read landed once the answer had
 * moved on. It answers undefined too where the cache holds no issue read, which the page never
 * meets, since it draws no slot until it holds one.
 */
export function readOlderComments(
  queryClient: QueryClient,
  key: string,
  outline: Outline
): Promise<ReadonlySet<string> | undefined> {
  const { queryKey } = outlineQuery(key, outline);
  const held = queryClient.getQueryData<TreeAnswer>(queryKey);
  const before = held === undefined ? undefined : olderCommentsBefore(held);
  if (before === undefined) return Promise.resolve(undefined);
  return joinedPage(commentPagesOut, queryClient, `${hashKey(queryKey)} ${before}`, () =>
    api
      .getIssueTree(key, { ...OUTLINE_QUERIES[outline], comments_before: before })
      .then((older) => {
        const now = queryClient.getQueryData<TreeAnswer>(queryKey);
        const query = queryClient.getQueryCache().find({ exact: true, queryKey });
        if (now === undefined || query === undefined || olderCommentsBefore(now) !== before) return;
        const merged = mergeCommentPage(now, older);
        commentPagesOf.set(query, { reached: olderCommentsBefore(merged) ?? null });
        writeKeepingStale(queryClient, query, queryKey, merged);
        return nodesBrought(queryClient, key, now, older);
      })
  );
}

/** A read whose pages past the first the page reads one at a time (R15): an outline's
 *  (`Outline`) or a filter's view (`TreeFilter`). */
type PagedRead = Outline | TreeFilter;

/** What `read` asks the tree route for beside a page's `cursor`, and the key its answer stands
 *  under in the cache: a view's at `version` where it is read at one (`viewQuery`). */
function pagedQuery(
  key: string,
  read: PagedRead,
  version: number | undefined
): { readonly query: TreeQuery; readonly queryKey: QueryKey } {
  if (read === "conversation" || read === "graph") {
    return { query: OUTLINE_QUERIES[read], queryKey: outlineQuery(key, read).queryKey };
  }
  return {
    query: viewRouteQuery(read, version),
    queryKey: viewQuery(key, read, version).queryKey,
  };
}

/** The next pages out, by client, each by its query and the cursor it reads
 *  (`readNextTreePage`). */
const treePagesOut = new WeakMap<
  QueryClient,
  Map<string, Promise<ReadonlySet<string> | undefined>>
>();

/**
 * Reads the page after the last one `read`'s answer of issue `key` holds (R15): one request with
 * the `cursor` that answer names, beside what the read asks the route for, and merges the page
 * into that answer in the cache, after the pages it holds, so each node stands where the read's
 * order puts it (`mergeTreePages`); the answer then names the page after it, and how many nodes
 * the read holds past it, where one remains. A press while that page is out joins it, and one
 * after it merged reads the next, so each page is read once whatever asks for it: the control
 * after the last row, its key, or an address that names a node no page read yet holds
 * (`useReadUntilHeld`). Where the cache holds no answer, or one that names no next page, it reads
 * nothing. A page that names a cursor the read has asked for already fails, naming the cursor,
 * and is not merged: the server named one page twice, so the pages past it are missing. A page
 * that lands once the answer has moved on - a read made again from the first page - is not merged
 * into it. The merge writes the answer by `setQueryData`, which the tree's subscription takes as
 * no write of the issue (`subscribeTreeFreshness`), and marks how far the read has got
 * (`treePagesOf`), so a read made again reads as far (`readTree`), and clears the read's stale
 * restart count (`staleRestartsOf`), since the read moved on. A query an event or a write had
 * marked stale stays marked, so the read it owes is still made. A page refused `409
 * TREE_CURSOR_STALE` (`isTreeCursorStale`) - the documents the read's first page opened changed
 * since - is not merged either: where the answer still names that page, it counts against the same
 * `TREE_READ_RESTARTS` bound (`staleRestartsOf`) as `readTree`'s walk. Up to `TREE_READ_RESTARTS`
 * times in one read it marks the restart (`staleRestarting`) so `readTree` carries the count on
 * and starts the read again from its first page, and the press waits for that read and is refused
 * where it is; while a write of the issue holds the read (`mayReadNow`), the read is owed until
 * the hold ends. On the next such refusal (`TREE_READ_RESTARTS` already spent), it starts no read
 * again: it refuses the query with the server's own error (keeping the held answer, and valid so
 * no new observer re-reads it until Retry or another explicit refresh asks for it again)
 * and rejects with that error, so the page stops asking for later pages (`useReadPages`) and draws
 * the outline's failed-read line and Retry (`useTreeRead`'s `failed`). A page refused otherwise
 * leaves the answer as it was, and the press may be made again. A view read at a `version`
 * (`viewQuery`) reads its next page at that version too, under its own key. It answers the ids the
 * page's tree draws the nodes the merged page brought by (`nodesBrought`), and undefined where it
 * merged no page: where it read nothing, where the page it read landed once the answer had moved
 * on, and where its page was refused as stale and restarted from the first page. It answers
 * undefined too where the cache holds no issue read, which the page never meets, since it draws no
 * slot until it holds one.
 */
export function readNextTreePage(
  queryClient: QueryClient,
  key: string,
  read: PagedRead,
  version?: number
): Promise<ReadonlySet<string> | undefined> {
  const { query, queryKey } = pagedQuery(key, read, version);
  const held = queryClient.getQueryData<TreeAnswer>(queryKey);
  const cursor = held === undefined ? undefined : nextTreeCursor(held);
  if (cursor === undefined) return Promise.resolve(undefined);
  return joinedPage(treePagesOut, queryClient, `${hashKey(queryKey)} ${cursor}`, () =>
    api.getIssueTree(key, { ...query, cursor }).then(
      (answered) => {
        const now = queryClient.getQueryData<TreeAnswer>(queryKey);
        const cached = queryClient.getQueryCache().find({ exact: true, queryKey });
        if (now === undefined || cached === undefined || nextTreeCursor(now) !== cursor) return;
        const walk = treePagesOf.get(cached);
        const asked = new Set([...(walk?.cursors ?? []), cursor]);
        nextCursorOf(key, query, answered, asked);
        treePagesOf.set(cached, {
          cursors: asked,
          pages: (walk?.pages ?? 1) + 1,
          walked: (walk?.walked ?? now.nodes?.length ?? 0) + (answered.nodes?.length ?? 0),
        });
        staleRestartsOf.delete(cached);
        writeKeepingStale(queryClient, cached, queryKey, mergeTreePages([now, answered]));
        return nodesBrought(queryClient, key, now, answered);
      },
      (error: unknown) => {
        if (!isTreeCursorStale(error)) throw error;
        const now = queryClient.getQueryData<TreeAnswer>(queryKey);
        const cached = queryClient.getQueryCache().find({ exact: true, queryKey });
        if (now === undefined || cached === undefined || nextTreeCursor(now) !== cursor) {
          return undefined;
        }
        const restarts = staleRestartsOf.get(cached) ?? 0;
        if (restarts >= TREE_READ_RESTARTS) {
          // Refuse the query with the server's own error, keeping the held answer and leaving it
          // valid (`isInvalidated: false`, as `subscribeTreeFreshness`'s `markValid` does) so no
          // new observer re-reads it until Retry or another explicit refresh asks for it again.
          cached.setState({
            error,
            errorUpdateCount: cached.state.errorUpdateCount + 1,
            errorUpdatedAt: Date.now(),
            fetchFailureCount: cached.state.fetchFailureCount + 1,
            fetchFailureReason: error,
            isInvalidated: false,
            status: "error",
          });
          throw error;
        }
        staleRestartsOf.set(cached, restarts + 1);
        staleRestarting.add(cached);
        return queryClient
          .invalidateQueries(
            { exact: true, queryKey },
            { cancelRefetch: false, throwOnError: true }
          )
          .finally(() => staleRestarting.delete(cached))
          .then(() => undefined);
      }
    )
  );
}

/**
 * The ids the page draws the rows of the nodes `page` brought by, `page` being a next page merged
 * into `held`: each node of it whose id `held` draws no node by, since a node whose row is drawn
 * already - the block of an ask the answer held, whose row is drawn by that block - is no node it
 * brought. Each is the id its rows are
 * drawn by, from the issue read and the asks read the page holds, which the tree is built from
 * (`tree-nodes.ts`' `nodeIdsIn`): a decision and a statement by its block in its document, an ask
 * by the block the asks read names it was indexed from. Where the cache holds no issue read, it
 * answers undefined, which the page never meets, since it draws no slot until it holds one. It
 * sends no read. An older comment page merged into `held` (`readOlderComments`) brings its nodes
 * by the same rule.
 */
function nodesBrought(
  queryClient: QueryClient,
  key: string,
  held: TreeAnswer,
  page: TreeAnswer
): ReadonlySet<string> | undefined {
  const issue = queryClient.getQueryData(issueQuery(key).queryKey);
  if (issue === undefined) return undefined;
  const asks = queryClient.getQueryData(issueAskThreadsQuery(key).queryKey);
  const idOf = nodeIdsIn({ asks, issue });
  const had = new Set((held.nodes ?? []).map(idOf));
  return new Set((page.nodes ?? []).filter((node) => !had.has(idOf(node))).map(idOf));
}

/** The next page of a read whose answer names one (`cursor`, R15): how many nodes the read holds
 *  after the pages read (`left`, the answer's `remaining`, undefined where it gives none), and
 *  how to read it (`readNextTreePage`), one request however often it is asked while that page is
 *  out, answering the ids the tree draws the nodes of the page it merged by, and undefined where
 *  it merged none. */
export interface NextTreePage {
  readonly left: number | undefined;
  readonly read: () => Promise<ReadonlySet<string> | undefined>;
}

/** The next page of the outline read the page holds (`OutlineChoice`), for the control after the
 *  outline's last row; undefined while its answer names none. It reads nothing until asked. */
export function useNextTreePage(issue: IssueDetails): NextTreePage | undefined {
  const {
    choice,
    read: { data: answer },
  } = useOutlineRead(issue.key);
  return useNextPage(issue.key, choice.outline, answer);
}

/** The next page of `filter`'s view read of issue `key`, for the control after the view's last
 *  row; undefined while the view holds no answer, or one that names none. Its observer is never
 *  enabled, so it sends nothing: the view is read where `ViewReadProvider` reads it. */
export function useNextViewPage(key: string, filter: TreeFilter): NextTreePage | undefined {
  const answer = useQuery({ ...viewQuery(key, filter), enabled: false }).data;
  return useNextPage(key, filter, answer);
}

/** The next page of `read`'s `answer` (`NextTreePage`), the same value while the answer names the
 *  same page and count. */
function useNextPage(
  key: string,
  read: PagedRead | undefined,
  answer: TreeAnswer | undefined
): NextTreePage | undefined {
  const queryClient = useQueryClient();
  const cursor = answer === undefined ? undefined : nextTreeCursor(answer);
  const left = answer === undefined ? undefined : nodesRemaining(answer);
  const readNext = useCallback(
    () =>
      read === undefined ? Promise.resolve(undefined) : readNextTreePage(queryClient, key, read),
    [key, queryClient, read]
  );
  return useMemo(
    () => (read === undefined || cursor === undefined ? undefined : { left, read: readNext }),
    [cursor, left, read, readNext]
  );
}

/** How the reading of a read's next pages, or of the pages the outline read has not loaded, for
 *  what no page read yet holds stands (`useReadUntilHeld`, `useReadUnloadedPages`). */
export interface PagesReading {
  /** Whether a page is being read: out, or asked for as the reading's effect runs, or, for the
   *  pages the outline read has not loaded, waiting on the view's first drawing to be asked for
   *  (`useTellViewDrawn`). */
  readonly reading: boolean;
  /** Whether the page the reading last asked for was refused, while the read still names that
   *  page as its next: nothing past it is read until a read of it answers. */
  readonly refused: boolean;
}

/**
 * Reads a read's pages one at a time (R15) while `wanted`: `page` names the page its answer names
 * to read next, by what that page reads from, undefined where none is left, and `readPage` reads
 * it, by the path every reader of that page takes, so a press, another reader, or this one asking
 * for a page that is out joins it, and each page is read once (`joinedPage`). Each page merged
 * draws the page again, and the caller says again whether it still wants one and which page is
 * next, so the reading ends with the page that brings what it wants, or once no page is left. It
 * asks for no page before `mayStart`, and is reading meanwhile. A page refused stops the reading
 * at that page, and the hook answers it refused for as long as the answer names that page as its
 * next: that is no last page, so what waits on the reading waits on it as on a page out, and the
 * controls that read that page again stay as its Retry; once a read of it answers, the reading
 * goes on. Answers whether it is still reading, and whether it stands refused.
 */
function useReadPages(
  page: string | undefined,
  readPage: () => Promise<unknown>,
  wanted: boolean,
  mayStart: boolean
): PagesReading {
  // The page that was refused, past which nothing is read.
  const [refusedAt, setRefusedAt] = useState<string | undefined>(undefined);
  const named = wanted && page !== undefined;
  const refused = named && page === refusedAt;
  const reading = named && !refused;
  useEffect(() => {
    if (!reading || !mayStart) return;
    readPage().catch(() => setRefusedAt(page));
  }, [mayStart, page, readPage, reading]);
  return { reading, refused };
}

/** The read of no page, for a reading that names none (`useReadPages`). */
const noPage = (): Promise<undefined> => Promise.resolve(undefined);

/**
 * Reads the next pages of the outline read the page holds, or of `outline`'s read where one is
 * given, one at a time by the cursor its answer names (`readNextTreePage`), while `wanted`: an
 * address, a chip or a key names a node no page read yet holds (R15). The caller says again at
 * each page merged whether the tree holds the node, so the reading ends with the page that brings
 * it, or with the last page (`useReadPages`). Answers whether it is still reading, which the
 * address's landing waits on as it waits on the reads the tree is built from: once the node is
 * drawn it lands on it, and once no page is left it falls back as it does today. A page refused as
 * stale (`409 TREE_CURSOR_STALE`) starts the read again from its first page (`readNextTreePage`)
 * at most `TREE_READ_RESTARTS` times in one read, and the reading goes on from the page that
 * read's answer names; the next such refusal refuses the read with the server's own error and
 * stops the reading at its cursor, with the outline's failed-read line and Retry to read again
 * from the first page. A page refused otherwise
 * stops the reading at its cursor, and the address's landing waits on it as on a page out, while
 * the control after the outline's last row, which reads that page again, stays as its Retry.
 * `outline`'s read, where it is given, is watched and never sent here: the caller sends it.
 */
export function useReadUntilHeld(
  issue: IssueDetails,
  wanted: boolean,
  outline?: Outline
): PagesReading {
  const choice = useOutlineChoice();
  const read = outline ?? choice.outline;
  const answer = useQuery(
    outline === undefined
      ? observedOutline(issue.key, choice)
      : { ...outlineQuery(issue.key, outline), enabled: false }
  ).data;
  const cursor = answer === undefined ? undefined : nextTreeCursor(answer);
  const next = useNextPage(issue.key, read, answer);
  return useReadPages(cursor, next?.read ?? noPage, wanted && next !== undefined, true);
}

/**
 * Reads the pages the outline read the page holds has not loaded (R15), one at a time, while
 * `wants` says its answer lacks what a reader names that such a page may hold (decision 563 (4),
 * decision 574 (B)): the Change of a decision the outline marks as one that may stand on a page
 * not loaded (`tree-drafts.ts`' `changeUnread`), which the header's count and the count of the
 * Decisions view's review list hold out of what waits on the reader until it is read; the comment
 * an address names once the next pages are read to their end; or the node a `?node=` address
 * names once neither Conversation's read nor Graph's holds it (`slots/body.tsx`). It reads the
 * next pages first, while the answer names one (`cursor`), each by `readNextTreePage`, the path
 * an address's reading takes (`useReadUntilHeld`), and then the older comment pages, while it
 * names one (`comments_before`), each by `readOlderComments`, the page the controls read. The
 * reading ends with the page that brings what it named, or once the answer names neither page
 * (`useReadPages`). It asks for no
 * page before the stage has drawn its view's first drawing from its reads (`useTellViewDrawn`):
 * the view's first row, or where it draws none, what it draws in their place. A frame the page
 * draws before that - the header's, with the answer held - starts nothing, so a load reads no page
 * past its first (decision 538), and no view's first drawing waits on a page read here (decisions
 * 563 (4) and 578 (2)). A page refused `409 TREE_CURSOR_STALE` starts the read again from its
 * first page at most `TREE_READ_RESTARTS` times in one read (`readNextTreePage`), after which it
 * refuses the read and stops the reading at that page, with the outline's failed-read line and
 * Retry to read again from the first page. A page refused otherwise stops the reading at that
 * page: the control after the outline's last row, and the controls above the outline and at the
 * foot of the Contents list, read it again. Answers whether it is still reading, which the
 * address's landing waits on as on the next pages.
 */
export function useReadUnloadedPages(
  issue: IssueDetails,
  wants: (answer: TreeAnswer) => boolean
): PagesReading {
  const queryClient = useQueryClient();
  const {
    choice: { outline },
    read: { data: answer },
  } = useOutlineRead(issue.key);
  const cursor = answer === undefined ? undefined : nextTreeCursor(answer);
  const before = answer === undefined ? undefined : olderCommentsBefore(answer);
  // The page read next, by what it reads from: the next page while the answer names one, then
  // the next older comment page.
  const page =
    cursor !== undefined
      ? `cursor ${cursor}`
      : before === undefined
        ? undefined
        : `before ${before}`;
  const named =
    outline !== undefined && answer !== undefined && page !== undefined && wants(answer);
  const drawn = useViewDrawn(issue.key, named);
  const next = cursor !== undefined;
  const readPage = useCallback(() => {
    if (outline === undefined) return Promise.resolve(undefined);
    const read = next ? readNextTreePage : readOlderComments;
    return read(queryClient, issue.key, outline);
  }, [issue.key, next, outline, queryClient]);
  return useReadPages(page, readPage, named, drawn);
}

/** The issues whose page's stage has drawn its view's first drawing, by client: how many stages
 *  say so of each issue's key (`useTellViewDrawn`, `useViewDrawn`). */
const viewsDrawn = new WeakMap<QueryClient, Held<ReadonlyMap<string, number>>>();

/** `client`'s issues whose view has drawn (`viewsDrawn`), made on the first ask. */
function drawnViewsOf(client: QueryClient): Held<ReadonlyMap<string, number>> {
  let held = viewsDrawn.get(client);
  if (held === undefined) {
    held = createHeld<ReadonlyMap<string, number>>(new Map());
    viewsDrawn.set(client, held);
  }
  return held;
}

/** How the page's stage says that its view has drawn (`useTellViewDrawn`): `tell` says it, and
 *  `told` answers whether it has said it since the stage mounted, so what would say it again can
 *  stop. */
export interface ViewDrawnTeller {
  readonly tell: () => void;
  readonly told: () => boolean;
}

/**
 * Answers how the page of issue `key` says that it has drawn its view's first drawing from its
 * reads, painted: the view's first row, or, where it draws none, the line or the foot it draws in
 * their place. The page's stage says it (`slots/stage.tsx`'s `StageSlot`), and nothing else, so
 * the pages the outline read has not loaded are read only from then on (`useReadUnloadedPages`):
 * a frame another surface draws first, the header's, starts no read. Said once, it holds while
 * the caller stays mounted; asked again it does nothing; once the stage leaves, the issue's page
 * has drawn nothing until a stage says so again. It draws nothing again of the stage itself. The
 * teller is one for each issue, so a stage drawn for another issue says it of that one anew.
 */
export function useTellViewDrawn(key: string): ViewDrawnTeller {
  const client = useQueryClient();
  const made = useMemo(() => {
    const held = drawnViewsOf(client);
    // Whether the caller is mounted, and whether it has said so of `key` since it mounted.
    let mounted = false;
    let told = false;
    const count = (by: number) => {
      const drawn = new Map(held.get());
      const now = (drawn.get(key) ?? 0) + by;
      if (now === 0) drawn.delete(key);
      else drawn.set(key, now);
      held.set(drawn);
    };
    return {
      mount: () => {
        mounted = true;
      },
      teller: {
        tell: () => {
          if (!mounted || told) return;
          told = true;
          count(1);
        },
        told: () => told,
      },
      unmount: () => {
        mounted = false;
        if (!told) return;
        told = false;
        count(-1);
      },
    };
  }, [client, key]);
  useEffect(() => {
    made.mount();
    return made.unmount;
  }, [made]);
  return made.teller;
}

/** Whether the page of issue `key` has drawn its view's first drawing (`useTellViewDrawn`), read
 *  while the caller `wants` a page, so a caller that wants none is drawn again for none of it. */
function useViewDrawn(key: string, wants: boolean): boolean {
  const held = drawnViewsOf(useQueryClient());
  const subscribe = useCallback(
    (listener: () => void) => (wants ? held.subscribe(listener) : () => {}),
    [held, wants]
  );
  return useSyncExternalStore(subscribe, () => wants && held.get().has(key));
}

/** `make`'s value for each role, made on the first ask for that role and the same value on
 *  every ask after. */
function byRole<Value>(make: (role: TreeFilter) => Value): (role: TreeFilter) => Value {
  const made = new Map<TreeFilter, { readonly value: Value }>();
  return (role) => {
    let held = made.get(role);
    if (held === undefined) {
      held = { value: make(role) };
      made.set(role, held);
    }
    return held.value;
  };
}

/**
 * Keeps the tree read and its views as fresh as the issue's other reads, and so each outline read
 * the page holds: Graph's, which is the tree read, and Conversation's (`Outline`), whichever it
 * holds, each read again with the pages and the older comment pages it had loaded (`readTree`). Two
 * signals tell it what can change them, and nothing is judged from the issue's other reads:
 *
 * - every event of the issue names the tree's key, and with it each view's, but those
 *   `event-refresh.ts`' `ownerTargets` lists at its guard: the app's refresh scheduler reads the
 *   tree and each open view once for it (`refreshQueries`), which never cancels a read in
 *   flight - a walk of many pages is not started over by each event of a burst - reads a query
 *   that is out once more when it settles, and starts one at most once a second, and marks stale
 *   a view no filter has on, which is read when its filter is next on; but the events of the
 *   block index catching up (`artifact.indexed`) of one issue are read once for each burst they
 *   come in, and so is the answer of an approval request (`ask.answered` of an ask of kind
 *   `approval`), which a pass sends right after its `artifact.indexed` where the approval it
 *   carries completes the request (`indexed-refresh.ts`' `indexedTreeTarget`); which events
 *   refresh no tree is said once, at `ownerTargets`' guard;
 * - every write of the issue the write store makes - one whose request's path names the issue,
 *   or whose surface names it (`WriteSpec.issue`) - holds the tree and its views from going out to
 *   landing or refusal (`onIssueWrite`). A write of another issue, or one naming none, holds
 *   nothing here.
 *
 * No read of the tree or of a view is sent while a write of the issue is out, with the live feed
 * up or down: no event says when a write has reached Dispatch, and a tree read made then reads a
 * tree Dispatch may not have changed yet. While one is out the tree and each view that holds an
 * answer or a refusal is disabled (`mayReadNow`), so the app's client, the scheduler and a new
 * observer send none of it; a first load, a view's first filter press and the reader's Retry are
 * sent at once, and each is owed one more read once the last write settles. An ask of a held read
 * - an event's, a refresh of every query, the subscription's own - only marks it stale, and is
 * owed at that settle too (`owedReads`). The hold ends a microtask after the last write landed
 * or was refused, so a write that goes out as it settles keeps it (`settle`), and each owed read
 * is asked for then, once: one observed is read once, and one nothing observes when something
 * next does. With the live feed down nothing tells of what the writes did, nor of an event lost
 * meanwhile, so that settle asks for the tree, every view and the decisions read besides; with the
 * feed up a write's event tells, and a write Dispatch refused, which changed nothing, reads
 * nothing. A block index burst that ends during the hold asks for the tree, which the hold owes,
 * and leaves the decisions read it held to the hold (`indexed-refresh.ts`'
 * `holdIndexedDecisions`), which that settle asks for beside the tree, the feed up or down, unless
 * the last write's landing refreshed every query, which read it already. A surface's callback
 * that runs once its write has landed (TanStack's `onSuccess`) runs after the hold ended.
 *
 * A refused tree or view read, its retries spent, with or without an answer held, stays refused
 * until the reader's Retry, an event of the issue that names the tree's key (each one but those
 * `ownerTargets` lists at its guard), the live feed coming back or a window focus while the feed
 * is down. TanStack marks a refused read stale, and tells of no stale mark put on a
 * query already stale, so the subscription marks each refused read valid once it is refused
 * (`markValid`): the next ask marks it stale again, heard, which is what lets a new observer read
 * it (`mayReadOnMount`) and what a hold owes. A window focus asks for each refused one only while
 * the feed is down (`liveFeedUp`) and no write of the issue is out, whose settle with the feed
 * down asks for the tree and every view itself; the feed coming back with its gap replayed whole
 * asks for each at once (`onLiveFeedBack`), since no replayed event need name the issue, and
 * after an incomplete replay the event feed's refresh of every query does. A read out as a focus
 * or a whole replay asks is owed: where it then ends refused it is asked for once more
 * (`owedOnRefusal`).
 *
 * It is one subscription for each client and issue, which outlives the stage that asks for it:
 * kept while a stage holds it, and after, for as long as the cache holds the issue's tree. Where
 * it ends while a write holds the tree, the decisions read a burst left to the hold is read as it
 * ends, with no outline left to draw beside it. Answers the release of this stage's hold.
 */
export function subscribeTreeFreshness(queryClient: QueryClient, key: string): () => void {
  let byKey = freshness.get(queryClient);
  if (byKey === undefined) {
    byKey = new Map();
    freshness.set(queryClient, byKey);
  }
  const held = byKey.get(key) ?? watchTree(queryClient, key, byKey);
  held.holders += 1;
  let released = false;
  return () => {
    if (released) return;
    released = true;
    held.holders -= 1;
    held.release();
  };
}

/** One issue's subscription (`subscribeTreeFreshness`), and how many stages hold it. */
interface TreeFreshness {
  holders: number;
  /** Ends the subscription where no stage holds it and the cache holds no tree of the issue. */
  readonly release: () => void;
}

/** Each client's subscriptions, by the issue's key. */
const freshness = new WeakMap<QueryClient, Map<string, TreeFreshness>>();

/** The subscription of issue `key`, entered in `byKey` until it ends. */
function watchTree(
  queryClient: QueryClient,
  key: string,
  byKey: Map<string, TreeFreshness>
): TreeFreshness {
  const cache = queryClient.getQueryCache();
  const writes = writesOf(queryClient);
  // Each outline read the page may hold: Graph's, the tree read, and Conversation's
  // (`OUTLINE_QUERIES`). Each is kept fresh as the tree read is, and a view follows whichever the
  // page holds.
  const outlines: readonly RefreshTarget[] = (Object.keys(OUTLINE_QUERIES) as Outline[]).map(
    (outline) => ({ exact: true, queryKey: outlineKey(outline, key) })
  );
  const decisions: RefreshTarget = {
    exact: true,
    queryKey: issueDecisionsQuery(key, true).queryKey,
  };
  // Each view's reads, by the view's key as a prefix: its read at no version, under that key, and
  // each read of it at a version (`viewQuery`), under that key with `{ v }` after it.
  const views: readonly RefreshTarget[] = TREE_FILTERS.map((filter) => ({
    queryKey: viewKey(key, filter),
  }));
  const treeAndViews: readonly RefreshTarget[] = [...outlines, ...views];
  // The tree's query and each view's, by the prefix they share.
  const treeQueries: QueryFilters = { queryKey: issueTreeKey(key) };
  let stopped = false;
  // The writes of the issue out, by id, as the write store tells of them (`onIssueWrite`): each
  // from going out to landing, refusal or being let go.
  const writesOut = new Set(writes.writesOutOf(key).map((write) => write.id));
  // Whether the hold's end waits for its microtask (`settle`).
  let settling = false;
  const holding = (): boolean => writesOut.size > 0 || settling;
  // The tree and view reads owed one read once the last write of the hold settles: each sent
  // while a write was out - a first load, a view's first filter press, the reader's Retry - and
  // each asked for while the write held it (`mayReadNow`), which sent nothing.
  const owedReads = new Set<string>();
  // The tree and view reads out when a window focus while the live feed was down, or the feed back
  // with its gap replayed whole, asked for every refused one (`askRefused`): each is asked for
  // once more where it ends refused.
  const owedOnRefusal = new Set<string>();
  // Whether the last write of the hold landed with the store refreshing every query
  // (`onIssueWrite`'s `refreshedAll`), which read every read the hold did not hold.
  let refreshedAll = false;
  // Marks a refused read valid, so its next ask is heard: TanStack marks a refused read stale,
  // and tells of no stale mark put on a query already stale, so an event's ask, or a refresh of
  // every query, of a refused read nothing observes would leave its next observer nothing to read
  // (`mayReadOnMount`), and one a write holds would not be owed. The mark is set on the query's
  // state with no notice to its observers: none draws whether a read is stale, and a notice would
  // draw every surface of it again for nothing.
  const markValid = (query: Query): void => {
    const { fetchStatus, isInvalidated, status } = query.state;
    if (status !== "error" || !isInvalidated || fetchStatus !== "idle") return;
    query.state = { ...query.state, isInvalidated: false };
  };
  const unsubscribe = cache.subscribe((event) => {
    const { query } = event;
    if (!matchQuery(treeQueries, query)) return;
    const hash = query.queryHash;
    if (event.type === "added") {
      // A tree or view query made while a write holds the issue's is held too, once it holds an
      // answer or a refusal (`mayReadNow`).
      if (holding()) heldByWrites.add(query);
      return;
    }
    if (event.type === "removed") {
      owedReads.delete(hash);
      owedOnRefusal.delete(hash);
      if (outlines.some((outline) => matchQuery(outline, query))) watcher.release();
      return;
    }
    if (event.type !== "updated") return;
    const { action } = event;
    // A read begun while a write of the issue is out - a first load, a view's first filter press,
    // the reader's Retry, which a write holds none of - reads a tree Dispatch may not have changed
    // yet, and is owed one more read once the last write settles. An ask of a held read sends
    // nothing (`mayReadNow`): the stale mark it puts on the query is the ask, owed then too.
    if ((action.type === "fetch" || action.type === "invalidate") && holding()) {
      owedReads.add(hash);
    }
    // A refused read is marked valid once the cache has told every listener of the refusal.
    if (action.type === "error") queueMicrotask(() => markValid(query));
    // A read a focus or the feed's return found out has ended: where it ended refused it is asked
    // for once more, outside this notification, since the cache is still dispatching the action
    // that ended it, and after it is marked valid, so the ask is heard.
    if (owedOnRefusal.has(hash) && query.state.fetchStatus === "idle") {
      owedOnRefusal.delete(hash);
      if (action.type === "error") {
        const target: RefreshTarget = { exact: true, queryKey: query.queryKey };
        queueMicrotask(() => {
          if (!stopped) refreshQueries(queryClient, [target]);
        });
      }
    }
  });
  // Takes the tree and each view whose read was refused and is not out, to ask for again: a window
  // focus while the live feed is down does, once no write of the issue is out, and the feed coming
  // back with its gap replayed whole. A refused view whose filter is off then is read when its
  // filter is next on, since the ask marks it stale (`mayReadOnMount`). A read out then is owed as
  // it is taken (`owedOnRefusal`), whoever asks for the rest, and asked for once more where it
  // ends refused.
  const takeRefused = (): RefreshTarget[] => {
    const refused: RefreshTarget[] = [];
    for (const query of treeAndViews.flatMap((target) => cache.findAll(target))) {
      if (query.state.fetchStatus !== "idle") owedOnRefusal.add(query.queryHash);
      else if (query.state.status === "error") {
        refused.push({ exact: true, queryKey: query.queryKey });
      }
    }
    return refused;
  };
  const askRefused = (): void => {
    const refused = takeRefused();
    if (refused.length > 0) refreshQueries(queryClient, refused);
  };
  // A window focus while the live feed is down reads a refused tree or view again; while a write
  // of the issue is out it reads nothing, since a read made then reads a tree Dispatch has not
  // changed yet, and the write's settle with the feed down reads the tree and every view itself.
  // While the feed is up its events tell, and a focus reads neither.
  const unfocus = focusManager.subscribe((focused) => {
    if (!focused || stopped || holding() || liveFeedUp(queryClient)) return;
    askRefused();
  });
  // The live feed coming back after a gap with the gap replayed whole reads a refused tree or
  // view again: no replayed event need name the issue. After an incomplete replay the event feed's
  // refresh of every query asks for each.
  const unfeed = onLiveFeedBack(queryClient, (replayComplete) => {
    if (replayComplete) askRefused();
  });
  // The hold of the issue's decisions read at a block index burst's end
  // (`indexed-refresh.ts`' `holdIndexedDecisions`), from the hold's beginning to its end: its
  // release answers whether a burst's end owed the read to the hold.
  let releaseDecisions: (() => boolean) | undefined;
  // Holds the tree and each view of the issue (`heldByWrites`), and the decisions read a block
  // index burst ends asking for (`releaseDecisions`). With `oweReadsOut`, each read out now is
  // owed one more read too (`owedReads`): a subscription that begins while a write of the issue
  // is out finds the first load out, which the stage sends as it mounts, before it holds this
  // subscription, and so sent while the write was out.
  const holdReads = (oweReadsOut = false): void => {
    releaseDecisions ??= holdIndexedDecisions(queryClient, key);
    for (const query of cache.findAll(treeQueries)) {
      heldByWrites.add(query);
      if (oweReadsOut && query.state.fetchStatus !== "idle") owedReads.add(query.queryHash);
    }
  };
  // Lets the tree, each view and the decisions read of the issue go, and answers whether a block
  // index burst's end owed the decisions read to the hold.
  const releaseReads = (): boolean => {
    for (const query of cache.findAll(treeQueries)) heldByWrites.delete(query);
    const decisionsOwed = releaseDecisions?.() === true;
    releaseDecisions = undefined;
    return decisionsOwed;
  };
  // A refused read from before this subscription began is marked valid as one refused since is,
  // and a subscription that begins while a write of the issue is out holds its reads at once.
  for (const query of cache.findAll(treeQueries)) markValid(query);
  if (holding()) holdReads(true);
  // The hold's end, a microtask after the last write of the issue landed or was refused, so a
  // write that goes out in the write store's telling of that settle keeps the hold. It lets the
  // tree and its views go, and asks for what the writes held, each once, so one observed is read
  // once and one nothing observes when something next does: with the live feed down, which tells
  // nothing of what the writes did nor of an event lost meanwhile, the tree, every view and the
  // decisions read - the decisions not where the last write's landing refreshed every query,
  // which read them already; with it up, each tree and view read owed - sent or asked for while
  // a write was out (`owedReads`), or marked stale meanwhile - and nothing for a write that
  // changed nothing, with the decisions read beside them where a block index burst ended during
  // the hold and left it to the hold (`releaseReads`), again not where the landing read it.
  const settle = (): void => {
    if (!settling) return;
    settling = false;
    if (stopped) return;
    const decisionsOwed = releaseReads();
    const owed = !liveFeedUp(queryClient)
      ? [...outlines, ...(refreshedAll ? [] : [decisions]), ...views]
      : [
          ...treeAndViews
            .flatMap((target) => cache.findAll(target))
            .filter((query) => owedReads.has(query.queryHash) || query.state.isInvalidated)
            .map((query): RefreshTarget => ({ exact: true, queryKey: query.queryKey })),
          ...(decisionsOwed && !refreshedAll ? [decisions] : []),
        ];
    owedReads.clear();
    if (owed.length > 0) refreshQueries(queryClient, owed);
  };
  // The hold, as the write store tells of the issue's writes: the first going out while none is
  // begins it and holds the tree, its views and the decisions read a burst's end asks for
  // (`holdReads`); the last landing, refused or let go ends it (`settle`).
  const unwrite = writes.onIssueWrite(key, (phase, write, refreshed) => {
    if (phase === "out") {
      const begins = !holding();
      writesOut.add(write.id);
      // A write of the issue that goes out as the last settles: the hold goes on.
      settling = false;
      if (begins) holdReads();
      return;
    }
    if (!writesOut.delete(write.id) || writesOut.size > 0) return;
    refreshedAll = refreshed;
    settling = true;
    queueMicrotask(settle);
  });
  const watcher: TreeFreshness = {
    holders: 0,
    release: () => {
      if (stopped || watcher.holders > 0) return;
      if (outlines.some((outline) => cache.find(outline) !== undefined)) return;
      stopped = true;
      const decisionsOwed = releaseReads();
      unsubscribe();
      unfocus();
      unfeed();
      unwrite();
      byKey.delete(key);
      // A decisions read a block index burst left to a hold that ends here, with the write still
      // out and no outline of the issue cached, is read now, since no settle will come: asked for
      // outside the cache's telling of the outline's removal, which may be what ends it.
      if (decisionsOwed) queueMicrotask(() => refreshQueries(queryClient, [decisions]));
    },
  };
  byKey.set(key, watcher);
  return watcher;
}
