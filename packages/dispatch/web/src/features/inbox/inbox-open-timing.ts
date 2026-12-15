import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import {
  type QueryClient,
  type QueryKey,
  queryOptions,
  type UseQueryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { createContext, type RefObject, use, useLayoutEffect, useRef, useState } from "react";

import { api } from "../../api/client";
import {
  agentConversationQuery,
  agentMessageReadOrder,
  agentMessagesQuery,
  askThreadQuery,
  issueQuery,
} from "../../api/queries";
import type { Actor, AskRead, CommentRead, MessageRead } from "../../api/types";
import {
  armInboxOpenBound,
  beginNamedPress,
  drawInboxOpenResult,
  dropNamedPress,
  type InboxPressRoute,
  type NamedInboxPress,
} from "../../lib/browser-timings";
import { renewInboxOpenBodies } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE, TIMING_MARK } from "../../lib/timing-contract";
import { startAgentStatesRead, useRegistrySettled } from "../refs/agent-registry";
import { commentQuery, messageQuery } from "../refs/reference-target";
import { isSessionActor } from "../refs/SessionName";
import { isDecisionAsk } from "./ask-decision";
import { decisionReadinessQuery } from "./decision-readiness";
import type { InboxListRow } from "./list-row";

export interface InboxOpenTiming {
  readonly press: NamedInboxPress;
  readonly isCurrent: () => boolean;
  readonly canTimeRead: (queryHash: string) => boolean;
  /** The thread's own query the open's result reads (the ask, comment list, message list or
   *  session messages), whether or not it held data at the press, and that read's route
   *  (`useInboxOpenRead`). No other read the result waits on, such as a document read, is held. */
  read?: { readonly hash: string; readonly route: InboxPressRoute };
  /** The number of result hooks (`useInboxOpenResult`) that currently have the result's data.
   *  At zero, the result still waits on its thread's own read for data. */
  ready: number;
  /** The hash of the query whose read the open times: its first attempt, and each retry the
   *  page makes of it (`useInboxOpenRead`). */
  timed?: string;
  result?: object;
}

interface InboxOpenSelection {
  readonly id: string;
  readonly priorReads: ReadonlySet<string>;
  readonly timing: InboxOpenTiming;
  readonly endBound: () => void;
}

/** Puts `next` in `slot`. The open it replaces is no longer the selection, so its bound ends. */
function select(
  slot: RefObject<InboxOpenSelection | undefined>,
  next: InboxOpenSelection | undefined
): void {
  const previous = slot.current;
  slot.current = next;
  if (previous !== next) previous?.endBound();
}

export function useInboxOpenTiming(
  selectedId: string | undefined,
  paneRef: RefObject<HTMLElement | null>
) {
  const client = useQueryClient();
  const slot = useRef<InboxOpenSelection | undefined>(undefined);
  useLayoutEffect(() => {
    // A filter can remove the pane while the selection still holds the row's ID.
    if (slot.current?.id !== selectedId || paneRef.current === null) select(slot, undefined);
  });
  useLayoutEffect(() => {
    const onVisibilityChange = () => {
      if (document.hidden) select(slot, undefined);
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      select(slot, undefined);
    };
  }, []);
  useLayoutEffect(
    () =>
      // A failed attempt can still be followed by a retry (`queryRetry`, `api/query-client.ts`).
      // Once the page gives the query up (`error` with no fetch out), the open sends no mark,
      // even if that query still holds cached data.
      client.getQueryCache().subscribe(({ query, type }) => {
        const open = slot.current?.timing;
        const { fetchStatus, status } = query.state;
        if (
          type === "updated" &&
          open?.read?.hash === query.queryHash &&
          status === "error" &&
          fetchStatus === "idle"
        ) {
          dropNamedPress(open.press);
        }
      }),
    [client]
  );

  const start = (id: string, event: Event | undefined) => {
    // A second press on this row does not replace its open.
    if (id === selectedId) {
      if (slot.current?.id !== id) select(slot, undefined);
      return;
    }
    const press = beginNamedPress(TIMING_MARK.inboxOpen, event);
    if (press?.name !== TIMING_MARK.inboxOpen) {
      select(slot, undefined);
      return;
    }
    // The thread can mount later, after a read that was in flight here has already settled.
    const priorReads = new Set<string>();
    for (const query of client.getQueryCache().getAll()) {
      if (query.state.data !== undefined || query.state.fetchStatus !== "idle") {
        priorReads.add(query.queryHash);
      }
    }
    const timing: InboxOpenTiming = {
      canTimeRead: (hash) => slot.current?.timing === timing && !slot.current.priorReads.has(hash),
      isCurrent: () => slot.current?.timing === timing,
      press,
      ready: 0,
    };
    // While the open's result has no data, its thread's own read is out while that read's query
    // fetches: an attempt of it is out, or the page waits to ask again after a failed one, whether
    // the open times that read or found it out already. A fetch of that query once the result has
    // its data is not that read, and no other read the result waits on, such as a document read,
    // is named.
    const readOut = () => {
      const { read } = timing;
      if (read === undefined || timing.ready > 0) return;
      const query = client.getQueryCache().get(read.hash);
      return query?.state.fetchStatus === "fetching" ? read.route : undefined;
    };
    select(slot, {
      endBound: armInboxOpenBound(press, timing.isCurrent, readOut),
      id,
      priorReads,
      timing,
    });
    return timing;
  };
  return { slot, start };
}

export const InboxOpenContext = createContext<InboxOpenTiming | undefined>(undefined);

/** The open's hold on its thread's own read, of `queryKey` and `route`: the open's result waits on
 *  that read while it has no data, and `read` times its attempts for the open's press when the
 *  open makes it. It is the only read an open names at its bound; a document read is never one. */
export function useInboxOpenRead(queryKey: QueryKey, route: InboxPressRoute) {
  const open = use(InboxOpenContext);
  const client = useQueryClient();
  const before = open === undefined ? undefined : client.getQueryState(queryKey);
  const cold = before === undefined || (before.data === undefined && before.fetchStatus === "idle");
  const queryHash =
    open === undefined ? undefined : client.defaultQueryOptions({ queryKey }).queryHash;
  useLayoutEffect(() => {
    // The open's result reads this query whether or not it holds data: a list the cache holds
    // can lack the thread's root, and the result then waits for the list's refetch. The open
    // waits on this read, timed or found already out, untimed: once the page gives it up, the
    // open ends (`useInboxOpenTiming`), and while the result has no data and the read is out at
    // the open's bound, the open's over-bound mark names its route (`armInboxOpenBound`). No
    // other read the result waits on, such as a document read, is named there.
    if (open === undefined || queryHash === undefined || !open.isCurrent() || open.press.marked) {
      return;
    }
    open.read = { hash: queryHash, route };
  }, [open, queryHash, route]);
  return {
    open,
    read: <T extends object>(request: (press?: NamedInboxPress) => Promise<T>) =>
      readInboxOpen(client, open, queryHash, cold, request),
  };
}

/** Both the pane's kind check and its card share the same ask query. */
export function useInboxAskRead(threadId: string) {
  const options = inboxAskQuery(threadId);
  const { open, read } = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.ask);
  const thread = useQuery(inboxAskQuery(threadId, read));
  return { open, thread };
}

type InboxOpenReader = <T extends object>(
  request: (press?: NamedInboxPress) => Promise<T>
) => Promise<T>;

function readInboxOpen<T extends object>(
  client: QueryClient,
  open: InboxOpenTiming | undefined,
  queryHash: string | undefined,
  cold: boolean,
  request: (press?: NamedInboxPress) => Promise<T>
): Promise<T> {
  if (open === undefined || queryHash === undefined || !open.isCurrent() || open.press.marked) {
    return request();
  }
  const query = client.getQueryCache().get(queryHash);
  if (query === undefined || query.state.data !== undefined) return request();
  // A read already out or answered at the press is not the open's to time. Once the open
  // starts its cold read, every retry while it still has no answer belongs to that same press.
  if (open.press.attempted ? open.timed !== queryHash : !cold || !open.canTimeRead(queryHash)) {
    return request();
  }
  open.timed = queryHash;
  return request(open.press).then((data) => {
    if (open.press.answeredRequestStart !== undefined) {
      open.result = data;
    }
    return data;
  });
}

const untimedRead: InboxOpenReader = (request) => request();

/** A post as its byline names it: by its author, and by whoever deleted it. */
interface Byline {
  readonly author: Actor;
  readonly deleted_by: Actor | null;
}

/** The sessions the bylines of `posts` name, with those among `heads`, each once. */
function postSessions(
  posts: readonly Byline[],
  heads: readonly (Actor | undefined)[] = []
): readonly string[] {
  const sessions = new Set<string>();
  for (const actor of [...heads, ...posts.flatMap((post) => [post.author, post.deleted_by])]) {
    if (actor !== undefined && actor !== null && isSessionActor(actor)) sessions.add(actor.id);
  }
  return [...sessions];
}

/** The sessions a comment thread's bylines name, which its draw waits on the registry for. */
export const commentSessions = (read: CommentRead) =>
  postSessions([read.comment, ...(read.replies ?? [])]);

/** The sessions a message conversation's bylines name: an issue message thread's, and an Agent
 *  conversation's, whose own session its body adds. */
export const messageSessions = (read: MessageRead) =>
  postSessions([read.message, ...(read.replies ?? [])]);

/** The sessions an ask's card names as it opens: its asker, its resolver and its replies'
 *  bylines, where its thread is at hand. */
export const askSessions = ({
  ask,
  replies,
}: Pick<AskRead, "ask"> & { readonly replies?: AskRead["replies"] }) =>
  postSessions(replies ?? [], [ask.author, ask.resolution?.actor]);

/** `answer`, once the registry's read of `sessions`, the ones it names, is out: the open's
 *  completion waits for the registry to settle for them (`useInboxOpenNaming`), so the read goes
 *  out at the answer rather than once the result's readers mount. */
function namingSessions<T>(client: QueryClient, answer: T, sessions: readonly string[]): T {
  startAgentStatesRead(client, { sessions });
  return answer;
}

/** The sessions of a result whose own read has not answered: none yet. */
const NO_SESSIONS: readonly string[] = [];

/**
 * Whether the open waits for the registry to settle the names its result draws: the caller puts
 * `INBOX_OPEN_NAMING_ATTRIBUTE` on the result while this answers true, and the result watch does
 * not complete while it stands (`names_pending`). The result draws at once, with whatever names
 * the registry holds; `sessions` are the ones it names - bylines, an ask's asker and resolver -
 * and undefined while its own read has not answered. The registry has settled for them once it
 * has answered for each, listed or not, once an attempt of its read has failed, or at once where
 * they are none (`useRegistrySettled`). Settled for `id`, it stays so while `id` is shown.
 * Where settling renamed what was drawn - a session the registry titles now that it did not title
 * when the result first drew - the result's bodies take a fresh paint, so the open's mark is the
 * paint of the names now drawn. Where it renamed nothing, the paints the watch has already kept
 * stand and complete the open.
 */
export function useInboxOpenNaming(
  id: string,
  sessions: readonly string[] | undefined,
  target: "thread" | "ask" = "thread"
): boolean {
  const [settledFor, setSettledFor] = useState<string | undefined>(undefined);
  const kept = settledFor === id;
  const { registry, settled } = useRegistrySettled({ sessions: sessions ?? NO_SESSIONS }, !kept);
  // The sessions the registry titled when the result first drew: a title it gives one of the
  // others later renames what was drawn.
  const [drawn, setDrawn] = useState<{
    readonly id: string;
    readonly titled: ReadonlySet<string>;
  }>();
  if (sessions !== undefined && drawn?.id !== id) {
    const titled = sessions.filter((session) => registry.title(session) !== undefined);
    setDrawn({ id, titled: new Set(titled) });
  }
  if (sessions !== undefined && settled && !kept) setSettledFor(id);
  const naming = sessions !== undefined && !settled && !kept;
  const titled = drawn?.id === id ? drawn.titled : undefined;
  const renamed =
    titled !== undefined &&
    (sessions ?? NO_SESSIONS).some(
      (session) => !titled.has(session) && registry.title(session) !== undefined
    );
  const waited = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    if (naming) {
      waited.current = id;
      return;
    }
    if (waited.current !== id) return;
    waited.current = undefined;
    if (!renamed) return;
    const result = inboxOpenResultSelector(id, target);
    renewInboxOpenBodies(
      [...document.querySelectorAll(`[${INBOX_OPEN_BODY_ATTRIBUTE}]`)].filter(
        (body) => body.closest(result) !== null
      )
    );
  }, [id, naming, renamed, target]);
  return naming;
}

export const inboxCommentQuery = (threadId: string, read: InboxOpenReader = untimedRead) =>
  queryOptions({
    ...commentQuery(threadId),
    queryFn: ({ client }) =>
      read((press) => api.getComment(threadId, press)).then((answer) =>
        namingSessions(client, answer, commentSessions(answer))
      ),
  });

export const inboxMessageQuery = (
  issueKey: string,
  threadId: string,
  read: InboxOpenReader = untimedRead
) =>
  queryOptions({
    ...messageQuery(issueKey, threadId),
    queryFn: ({ client }) =>
      read((press) => api.getMessage(issueKey, threadId, press)).then((answer) =>
        namingSessions(client, answer, messageSessions(answer))
      ),
  });

const inboxAskQuery = (
  threadId: string,
  read: InboxOpenReader = untimedRead,
  answered?: (answer: AskRead) => void
) =>
  queryOptions({
    ...askThreadQuery(threadId),
    queryFn: ({ client }) =>
      read((press) => api.getAsk(threadId, press)).then((answer) => {
        answered?.(answer);
        return namingSessions(client, answer, askSessions(answer));
      }),
  });

export const inboxAgentQuery = (sessionId: string, read: InboxOpenReader = untimedRead) =>
  queryOptions({
    ...agentMessagesQuery(sessionId),
    queryFn: () => read((press) => api.listAgentMessages(sessionId, press)),
  });

/** Sends the read of `query` at the press that opens a row, unless the cache holds its answer or a
 *  read of it is out; `beforeFetch` runs just before it is sent. Whoever draws the read keeps the
 *  query and its errors. */
export function startPressRead<T, TKey extends QueryKey>(
  client: QueryClient,
  query: UseQueryOptions<T, Error, T, TKey>,
  beforeFetch?: () => void
): void {
  const options = client.defaultQueryOptions(query);
  const before = client.getQueryState(options.queryKey);
  if (before !== undefined && (before.data !== undefined || before.fetchStatus !== "idle")) return;
  beforeFetch?.();
  // fetchQuery/prefetchQuery disable an unspecified retry. Fetch the cache query as an
  // observer does, with the same client defaults.
  void client
    .getQueryCache()
    .build(client, options)
    .fetch(options)
    .catch(() => {});
}

/** Sends the reads a decision block's column draws its early form from (`DocumentPane`) - its
 *  issue's and its block's readiness, under that column's own keys - as soon as the ask's own read
 *  answers which they are, rather than once the column has drawn the ask and mounted. The column
 *  then joins them, and keeps the queries and their errors. */
function startDecisionDocumentReads(client: QueryClient, answer: AskRead, threadId: string): void {
  const { ask } = answer;
  if (ask.id !== threadId || !isDecisionAsk(ask)) return;
  if (ask.issue_key !== null) startPressRead(client, issueQuery(ask.issue_key));
  startPressRead(client, decisionReadinessQuery(ask.block_artifact.id, ask.block_id));
}

/** Drops the pressed thread's own cached read when it is a comment thread's or an issue message
 *  conversation's, a live event has marked it stale since it was last read, and nothing draws it.
 *  The issue page reads the thread's owner list again when that event lands there, and that list
 *  then holds the change, so drawing the stale read could show less than it. It runs before the
 *  press records the reads it found (`useInboxOpenTiming`), so the press's read is the open's cold,
 *  timed read, which the open waits on. */
export function dropStaleRowRead(client: QueryClient, row: InboxListRow | undefined): void {
  if (row?.kind !== "thread") return;
  const thread = inboxThreadRow(row.thread);
  let queryKey: QueryKey | undefined;
  if (thread.kind === "message") {
    if (thread.issue !== undefined) {
      queryKey = inboxMessageQuery(thread.issue.key, thread.thread_id).queryKey;
    }
  } else if (
    thread.kind !== "agent" &&
    thread.kind !== "ask" &&
    (thread.issue !== undefined || thread.document !== undefined)
  ) {
    queryKey = inboxCommentQuery(thread.thread_id).queryKey;
  }
  if (queryKey === undefined) return;
  const query = client.getQueryCache().find({ exact: true, queryKey });
  if (
    query === undefined ||
    !query.state.isInvalidated ||
    query.state.fetchStatus !== "idle" ||
    query.getObserversCount() > 0
  ) {
    return;
  }
  client.getQueryCache().remove(query);
}

/** Starts the pressed thread's own cold read, and then the registry's read of every session the
 *  row names (an Agent row's session; a Reply row's root and newest reply's authors and whoever
 *  deleted either; a question's asker, resolver and replies' authors), which the open's
 *  completion waits on; its body keeps the queries and their errors. A question comes with its
 *  facts in its row, so no read of it goes out here. */
export function startInboxRowRead(
  client: QueryClient,
  row: InboxListRow | undefined,
  open: InboxOpenTiming | undefined
): void {
  if (row?.kind === "ask") {
    startAgentStatesRead(client, { sessions: askSessions({ ask: row.ask, ...row.ask.thread }) });
    return;
  }
  if (row?.kind !== "thread") return;
  const start = <T extends object, TKey extends QueryKey>(
    route: InboxPressRoute,
    build: (read: InboxOpenReader) => UseQueryOptions<T, Error, T, TKey>,
    beforeFetch?: () => void
  ) => {
    let queryHash: string;
    const options = client.defaultQueryOptions(
      build((request) => readInboxOpen(client, open, queryHash, true, request))
    );
    queryHash = options.queryHash;
    startPressRead(client, options, () => {
      beforeFetch?.();
      if (open?.isCurrent() && !open.press.marked) {
        open.read = { hash: options.queryHash, route };
      }
    });
  };
  const thread = inboxThreadRow(row.thread);
  if (thread.kind === "agent") {
    start(
      DISPATCH_TIMING_GET_ROUTES.live,
      (read) => inboxAgentQuery(thread.session.id, read),
      () => {
        // Register both orders before the first list request, just as AgentThreadBody does.
        agentMessageReadOrder(client, agentMessagesQuery(thread.session.id).queryKey);
        agentMessageReadOrder(
          client,
          agentConversationQuery(thread.session.id, thread.thread_id).queryKey
        );
      }
    );
  } else if (thread.kind === "ask") {
    // A decision block's ask opens its document's column, whose reads need the ask's block: they
    // go out from the ask's answer, while the open is still the reader's.
    start(DISPATCH_TIMING_GET_ROUTES.ask, (read) =>
      inboxAskQuery(thread.thread_id, read, (answer) => {
        if (open === undefined || open.isCurrent()) {
          startDecisionDocumentReads(client, answer, thread.thread_id);
        }
      })
    );
  } else if (thread.kind === "message") {
    const issueKey = thread.issue?.key;
    if (issueKey !== undefined) {
      start(DISPATCH_TIMING_GET_ROUTES.issueMessage, (read) =>
        inboxMessageQuery(issueKey, thread.thread_id, read)
      );
    }
  } else if (thread.issue !== undefined || thread.document !== undefined) {
    start(DISPATCH_TIMING_GET_ROUTES.comment, (read) => inboxCommentQuery(thread.thread_id, read));
  }
  startAgentStatesRead(client, {
    sessions:
      thread.kind === "agent"
        ? [thread.session.id]
        : postSessions(
            [],
            [thread.root_author, thread.deleted_by, thread.reply.author, thread.reply.deleted_by]
          ),
  });
}

/** Where the open's result for `threadId` stands in the reading column. An ask's result is its
 *  card, its record, an approval's question, or a decision: its early form, or its placed block. */
export function inboxOpenResultSelector(threadId: string, target: "thread" | "ask"): string {
  const id = CSS.escape(threadId);
  return target === "ask"
    ? `#inbox-pane :is([data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-approval-question="${id}"], [data-inbox-decision="${id}"])`
    : `#inbox-pane [data-inbox-thread="${id}"]`;
}

/** Watches for the draw of the open's result once its data is there. The reading pane also calls
 *  this with no data for a thread, so each ready call holds its own count until its cleanup.
 *  An empty call cannot clear another call's readiness. */
export function useInboxOpenResult(
  open: InboxOpenTiming | undefined,
  data: object | undefined,
  threadId: string,
  target: "thread" | "ask" = "thread"
): void {
  const hasResult = data !== undefined;
  const matchesResponse = hasResult && open?.result === data;
  useLayoutEffect(() => {
    if (open === undefined || !hasResult) return;
    open.ready += 1;
    return () => {
      open.ready -= 1;
    };
  }, [hasResult, open]);
  useLayoutEffect(() => {
    if (open === undefined || !hasResult) return;
    return drawInboxOpenResult(
      open.press,
      inboxOpenResultSelector(threadId, target),
      open.isCurrent,
      matchesResponse,
      threadId
    );
  }, [hasResult, matchesResponse, open, target, threadId]);
}
