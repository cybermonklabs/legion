/**
 * The reads of Threads (dispatch://INFRA-5704/spec#b-r-all to #b-r-row): the three pages of All and
 * Mine, Agents' page, and the events read the marks count from (R3 to R7). The list's search, its
 * sort and its filters narrow each page through the routes' own parameters (dispatch://INFRA-6935,
 * content SF-2 to SF-9, the server's S1 to S7): `routePlans` names the routes a choice reads under
 * its filters, `pageNarrowing` the search and the sort every one of them takes, and
 * `routePagesQuery` the read of one of them.
 *
 * Each read stands under a key whose prefix a rule of `api/event-refresh.ts` already refreshes,
 * so a comment, message, ask or issue event of the issue reads it again and neither that file nor
 * `api/queries.ts` changes (R14, R18): a comment event refreshes
 * `["comments", key]`, a message event `["issue-messages", key]`, an ask event `["asks", key]`, and
 * every issue event `["events", key]`. No key here meets the Conversation tab's
 * `["asks", key, "thread"]` or a document's `["comments", key, { artifact }]`. A page with no
 * narrowing stands under the key it always had, so its cache and its readers stay as they were.
 *
 * The other two reads R6 and R7 name are the page's own and are read where they are defined: the
 * reader's state is `userStateQuery()` (`api/queries.ts`), and the reader's unread threads are
 * `dashboardRepliesQuery` (`features/dashboard/useWaitingItems.ts`), which the header's count
 * sends, so the page sends each once.
 */
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import { infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";

import { ApiError, api } from "../../../api/client";
import { type EventPages, mergeEventPages } from "../../../api/event-feed";
import { queryRetry } from "../../../api/query-client";
import {
  THREAD_STATES,
  type ThreadKind,
  type ThreadSort,
  type ThreadSortOrder,
  type ThreadState,
} from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-target";
import type { ThreadPage } from "./thread-merge";

/** How many threads a page of a route holds, and how many rows a page of a choice draws (R2,
 *  R3's `limit=20`, content PG-1). */
export const THREADS_PAGE = 20;

/** How many events the first page of the events read holds, as the server answers it at most
 *  (R7's newest 200). */
export const EVENTS_PAGE = 200;

/** Whether `error` is what a page read rejects with where the build that answered serves no page:
 *  one from before the pages answers the route's bare list while a release rolls out
 *  (`threadPageNotOffered` in `api/client.ts`), and a read again would reach the same build as
 *  likely as not. Threads draws its older-build sentence for it. */
export function isOlderBuild(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 404 &&
    error.code === "NOT_FOUND" &&
    error.message === NO_ROUTE_ROLLING_RELEASE_MESSAGE
  );
}

/** A page read is retried as every read of the page is (`queryRetry`), but an older build's bare
 *  list, which `queryRetry` would read twice more as a `404`. */
function pageRetry(failureCount: number, error: unknown): boolean {
  return !isOlderBuild(error) && queryRetry(failureCount, error);
}

/** What narrows every page a choice reads (content SF-2, SF-9; S1, S6, S7): the search's words,
 *  and the sort and its direction where they are not the routes' own, last activity and newest
 *  first. A field that holds its default is absent, from the read and from its key alike. */
export interface PageNarrowing {
  readonly q?: string;
  readonly order?: "started";
  readonly dir?: "asc";
}

/** The narrowing of the list's search `q` and its sort, as the routes take them. */
export function pageNarrowing(q: string, sort: ThreadSort, order: ThreadSortOrder): PageNarrowing {
  const narrowing: { q?: string; order?: "started"; dir?: "asc" } = {};
  if (q !== "") narrowing.q = q;
  if (sort === "started") narrowing.order = "started";
  if (order === "oldest") narrowing.dir = "asc";
  return narrowing;
}

/** The kinds of an ask, as the asks route's `kind` takes them (S2). */
const ASK_KINDS = ["question", "approval", "decision"] as const;
type AskKind = (typeof ASK_KINDS)[number];

/** Each state of Filter's State field, as the asks route's `state` takes it: closed without an
 *  answer is `resolved` (S5). */
const ASK_STATES: Readonly<Record<ThreadState, "answered" | "open" | "resolved">> = {
  answered: "answered",
  closed: "resolved",
  open: "open",
};

/** One route a choice reads, with what narrows it to the kinds and the states Filter picks. */
export type RoutePlan =
  /** The comment threads; `onText` keeps those on text (`true`) or the others (S3). */
  | { readonly route: "comments"; readonly onText?: "false" | "true" }
  /** The message threads; `target` keeps those whose root goes to an agent (`agent`) or to none,
   *  an agent's note (`none`, S4). */
  | { readonly route: "messages"; readonly target?: "agent" | "none" }
  /** The asks; `kinds` keeps those kinds (S2), and `state` the asks in that state (S5). */
  | {
      readonly route: "asks";
      readonly kinds?: readonly AskKind[];
      readonly state?: "answered" | "open" | "resolved";
    };

/**
 * The routes a choice reads under Filter's Kind and State (content SF-5, SF-6), in the order All
 * merges them: the comments', the messages' and the asks'. With no kind picked every route is
 * read; else each route whose kinds hold one picked, with its own parameter where only part of
 * its kinds is picked. A state reads the asks route alone, once for each state picked, since the
 * route takes one. Agents (`agents`) reads the message route alone, which no state narrows.
 */
export function routePlans(
  { kind, state }: { readonly kind: readonly ThreadKind[]; readonly state: readonly ThreadState[] },
  agents = false
): readonly RoutePlan[] {
  const every = kind.length === 0;
  const asks = ASK_KINDS.filter((one) => kind.includes(one));
  const askKinds = every || asks.length === ASK_KINDS.length ? undefined : asks;
  const message = kind.includes("message");
  const note = kind.includes("note");
  const messages: readonly RoutePlan[] =
    every || message || note
      ? [{ route: "messages", target: message === note ? undefined : message ? "agent" : "none" }]
      : [];
  if (agents) return state.length > 0 ? [] : messages;
  if (state.length > 0) {
    if (!every && asks.length === 0) return [];
    return THREAD_STATES.filter((one) => state.includes(one)).map(
      (one): RoutePlan => ({ kinds: askKinds, route: "asks", state: ASK_STATES[one] })
    );
  }
  const comment = kind.includes("comment");
  const text = kind.includes("text");
  const comments: readonly RoutePlan[] =
    every || comment || text
      ? [{ onText: comment === text ? undefined : text ? "true" : "false", route: "comments" }]
      : [];
  const askPages: readonly RoutePlan[] =
    every || asks.length > 0 ? [{ kinds: askKinds, route: "asks" }] : [];
  return [...comments, ...messages, ...askPages];
}

/** Who a route's pages are read for: `author`, an actor each thread holds an entry of (Mine's
 *  reader, With's pick); `person`, the message route's `in` (All and Mine) or `none` (Agents); and
 *  the search and the sort. */
export interface RouteReads {
  readonly author?: string;
  readonly narrowing: PageNarrowing;
  readonly person: "in" | "none";
}

/** The key of one route's pages under `reads`: the key each page always had, with the route's
 *  narrowing beside it while one stands. */
function routePagesKey(key: string, plan: RoutePlan, { author, narrowing, person }: RouteReads) {
  switch (plan.route) {
    case "comments":
      return [
        "comments",
        key,
        "threads",
        { author, person: "in", ...narrowing, on_text: plan.onText },
      ] as const;
    case "messages":
      return [
        "issue-messages",
        key,
        "threads",
        { author, person, ...narrowing, target: plan.target },
      ] as const;
    case "asks":
      return [
        "asks",
        key,
        "threads",
        { author, ...narrowing, kind: plan.kinds, state: plan.state },
      ] as const;
  }
}

/** One page of one route, from `before`, the position the page above it names. Every ask row
 *  carries its thread (`thread=1`); no ask read carries `person` (R5). Every page is read in its
 *  rows' form (`replies=row`, dispatch://INFRA-6935 S9): each thread holds its newest replies
 *  alone, with its reply count and its authors, which is all a row draws and counts. */
function readRoutePage(
  key: string,
  plan: RoutePlan,
  { author, narrowing, person }: RouteReads,
  before: string | null
): Promise<ThreadPage> {
  const page = {
    author,
    before: before ?? undefined,
    limit: THREADS_PAGE,
    replies: "row" as const,
    ...narrowing,
  };
  switch (plan.route) {
    case "comments":
      return api.listCommentThreads(key, { ...page, on_text: plan.onText, person: "in" });
    case "messages":
      return api.listMessageThreads(key, { ...page, person, target: plan.target });
    case "asks":
      return api.listAskThreads(key, {
        ...page,
        kind: plan.kinds === undefined ? undefined : [...plan.kinds],
        state: plan.state,
        thread: "1",
      });
  }
}

/** The pages of one route a choice reads (`routePlans`) for `reads`: each page's parameter is the
 *  `before` of the page above it. */
export const routePagesQuery = (key: string, plan: RoutePlan, reads: RouteReads) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: routePagesKey(key, plan, reads),
    queryFn: ({ pageParam }) => readRoutePage(key, plan, reads, pageParam),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

/** All's comment pages with no narrowing, or Mine's with `author` the reader's login (R3, R4), as
 *  the route answers them: the cache `routePagesQuery` reads them into, typed as the route types
 *  its rows, for a reader that changes a row there. */
export const commentThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: routePagesKey(key, { route: "comments" }, { author, narrowing: {}, person: "in" }),
    queryFn: ({ pageParam }) =>
      api.listCommentThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        person: "in",
        replies: "row",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

/** The message pages with no narrowing of All and Mine (`person=in`) or of Agents (`person=none`,
 *  R5), as `commentThreadsQuery` is typed for the comment pages. */
export const messageThreadsQuery = (key: string, person: "in" | "none", author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: routePagesKey(key, { route: "messages" }, { author, narrowing: {}, person }),
    queryFn: ({ pageParam }) =>
      api.listMessageThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        person,
        replies: "row",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

/** The ask pages with no narrowing of All, or of Mine with `author` the reader's login, as
 *  `commentThreadsQuery` is typed for the comment pages. */
export const askThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: routePagesKey(key, { route: "asks" }, { author, narrowing: {}, person: "in" }),
    queryFn: ({ pageParam }) =>
      api.listAskThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: THREADS_PAGE,
        replies: "row",
        thread: "1",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

/**
 * The events read the marks count from (R7): the `["events", key]` infinite query in the shape
 * that today's Activity tab (`features/activity/ActivityTab.tsx`) and the new page's history
 * (`IssueHistory.tsx` on dispatch://INFRA-3948) send, a first page of the newest 200, so the page
 * holds one copy and sends one read. The feed (`api/event-feed.ts`,
 * `prependEventToLog`) prepends each event as it is published, and a refetch whose read predates
 * one of them must not take it back, so the merge is the same `mergeEventPages`.
 */
export const threadEventsQuery = (key: string) =>
  infiniteQueryOptions({
    initialPageParam: null as number | null,
    queryKey: ["events", key],
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        key,
        pageParam === null
          ? { limit: EVENTS_PAGE, order: "desc" }
          : { before: pageParam, limit: EVENTS_PAGE }
      ),
    // A page can hold more than the server's 200 once streamed events sit above a full response
    // (mergeEventPages, prependEventToLog). It is still a full page with older events beneath it.
    getNextPageParam: (page) => (page.length >= EVENTS_PAGE ? page.at(-1)?.seq : undefined),
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
