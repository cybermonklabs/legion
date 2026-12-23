import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import {
  type QueryClient,
  type QueryKey,
  queryOptions,
  type UseQueryOptions,
  useQuery,
} from "@tanstack/react-query";
import type { RefObject } from "react";

import { api } from "../../api/client";
import { agentMessagesQuery, askThreadQuery, issueQuery } from "../../api/queries";
import type {
  Actor,
  Ask,
  AskRead,
  CommentRead,
  MessageRead,
  MyReplyAgentRow,
  MyReplyThreadRow,
} from "../../api/types";
import type { InboxPressRoute } from "../../lib/browser-timings";
import { startAgentStatesRead } from "../refs/agent-registry";
import { cancelGatheredFetch, commentQuery, messageQuery } from "../refs/reference-target";
import { isSessionActor } from "../refs/SessionName";
import { type AskDecisionBlock, isDecisionAsk } from "./ask-decision";
import { decisionReadinessQuery } from "./decision-readiness";
import {
  type InboxOpenReader,
  type InboxOpenTiming,
  readInboxOpen,
  untimedRead,
  useInboxOpenRead,
} from "./inbox-open-timing";
import { type InboxListRow, rowId } from "./list-row";

/** Both the pane's kind check and its card share the same ask query. */
export function useInboxAskRead(threadId: string) {
  const options = inboxAskQuery(threadId);
  const { open, read } = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.ask);
  const thread = useQuery(inboxAskQuery(threadId, read));
  return { open, thread };
}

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

/** The sessions a comment thread's bylines name. */
const commentSessions = (read: CommentRead) =>
  postSessions([read.comment, ...(read.replies ?? [])]);

/** The sessions an issue message thread's bylines name. */
const messageSessions = (read: MessageRead) =>
  postSessions([read.message, ...(read.replies ?? [])]);

/** The sessions an ask's card names as it opens: its asker, its resolver and its replies'
 *  bylines, where its thread is at hand. */
const askSessions = ({
  ask,
  replies,
}: Pick<AskRead, "ask"> & { readonly replies?: AskRead["replies"] }) =>
  postSessions(replies ?? [], [ask.author, ask.resolution?.actor]);

/** The sessions a thread's row names: an Agent row's session, and a Reply row's root and newest
 *  reply's authors and whoever deleted either. */
const threadRowSessions = (thread: MyReplyThreadRow | MyReplyAgentRow) =>
  thread.kind === "agent"
    ? [thread.session.id]
    : postSessions(
        [],
        [thread.root_author, thread.deleted_by, thread.reply.author, thread.reply.deleted_by]
      );

/** `answer`, once the registry's read of `sessions`, the ones it names, is out: the open's
 *  completion waits for the registry to settle for the sessions its bylines in view draw
 *  (`SessionName`), so the read goes out at the answer rather than once the bylines mount. */
function namingSessions<T>(client: QueryClient, answer: T, sessions: readonly string[]): T {
  startAgentStatesRead(client, { sessions });
  return answer;
}

/** The one read of a comment thread, `GET /api/v1/comments/{id}` under `["comment", id]`, which
 *  the pane observes and the press sends (`startInboxRowRead`); cancelled when the last observer
 *  that took it leaves. */
export const inboxCommentQuery = (threadId: string, read: InboxOpenReader = untimedRead) =>
  queryOptions({
    ...commentQuery(threadId),
    queryFn: ({ client, signal }) =>
      read((press) => api.getComment(threadId, press, signal)).then((answer) =>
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
    queryFn: ({ client, signal }) =>
      read((press) => api.getMessage(issueKey, threadId, press, signal)).then((answer) =>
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
    queryFn: ({ client, signal }) =>
      read((press) => api.getAsk(threadId, press, signal)).then((answer) => {
        answered?.(answer);
        return namingSessions(client, answer, askSessions(answer));
      }),
  });

export const inboxAgentQuery = (sessionId: string, read: InboxOpenReader = untimedRead) =>
  queryOptions({
    ...agentMessagesQuery(sessionId),
    queryFn: ({ signal }) =>
      read((press) => api.listAgentMessages(sessionId, press, undefined, signal)),
  });

/** The fetch each press read started (`startPressRead`), by the cache's query, until that fetch
 *  settles: the only fetches `cancelLeftRowRead` cancels. */
const pressFetches = new WeakMap<object, Promise<unknown>>();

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
  const cached = client.getQueryCache().build(client, options);
  const sent = cached.fetch(options);
  pressFetches.set(cached, sent);
  const settled = () => {
    if (pressFetches.get(cached) === sent) pressFetches.delete(cached);
  };
  void sent.then(settled, settled);
}

/** Sends the reads a decision block's column draws its early form from (`DocumentPane`) - its
 *  issue's and its block's readiness, under that column's own keys - from the ask's own facts, so
 *  they are out before the column has drawn the ask and mounted. The column then joins them, and
 *  keeps the queries and their errors. A decision question comes with its facts in its row, so
 *  its readiness read is the read its result waits on: its press times it for `open`, and the
 *  open names it at its bound while it is out, sent here or already out at the press. */
function startDecisionDocumentReads(
  client: QueryClient,
  ask: Pick<Ask, "issue_key"> & AskDecisionBlock,
  open?: InboxOpenTiming
): void {
  // A skipped decision's issue read is aborted (`cancelLeftRowRead`), so this read alone takes its
  // query's signal; every other view of the issue keeps finishing its read into the cache.
  const issueKey = ask.issue_key;
  if (issueKey !== null) {
    startPressRead(client, {
      ...issueQuery(issueKey),
      queryFn: ({ signal }) => api.getIssue(issueKey, signal),
    });
  }
  let queryHash: string;
  const options = client.defaultQueryOptions(
    decisionReadinessQuery(ask.block_artifact.id, ask.block_id, (request) =>
      readInboxOpen(client, open, queryHash, true, request)
    )
  );
  queryHash = options.queryHash;
  if (open?.isCurrent() && !open.press.marked) {
    open.readiness = { hash: queryHash, route: DISPATCH_TIMING_GET_ROUTES.readiness };
  }
  startPressRead(client, options);
}

/** The key of the pressed row's own read (`startInboxRowRead`); undefined for a question, whose
 *  facts come in its row, and for a comment or message thread on no issue and in no document. */
function rowReadKey(row: InboxListRow | undefined): QueryKey | undefined {
  if (row?.kind === "answered") return inboxAskQuery(row.answered.id).queryKey;
  if (row?.kind !== "thread") return undefined;
  const thread = inboxThreadRow(row.thread);
  if (thread.kind === "agent") return inboxAgentQuery(thread.session.id).queryKey;
  if (thread.kind === "ask") return inboxAskQuery(thread.thread_id).queryKey;
  if (thread.kind === "message") {
    return thread.issue === undefined
      ? undefined
      : inboxMessageQuery(thread.issue.key, thread.thread_id).queryKey;
  }
  return thread.issue === undefined && thread.document === undefined
    ? undefined
    : inboxCommentQuery(thread.thread_id).queryKey;
}

/** Drops the pressed thread's own cached read when it is a comment thread's or an issue message
 *  conversation's, a live event has marked it stale since it was last read, and nothing draws it.
 *  The issue page reads the thread's owner list again when that event lands there, and that list
 *  then holds the change, so drawing the stale read could show less than it. It runs before the
 *  press records the reads it found (`useInboxOpenTiming`), so the press's read is the open's cold,
 *  timed read, which the open waits on. */
export function dropStaleRowRead(client: QueryClient, row: InboxListRow | undefined): void {
  if (row?.kind !== "thread" || row.thread.kind === "agent" || row.thread.kind === "ask") return;
  const queryKey = rowReadKey(row);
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

/** Cancels the pressed row's own read where a view on the page sent it in the page's reads and
 *  it has not answered (`cancelGatheredFetch`): a document in the reading column reads there, held
 *  while its first wave mounts, the threads of its decision blocks' footers and the comments and
 *  messages its links name. An open's own read is never the page's to hold. It runs before the
 *  press records the reads it found (`useInboxOpenTiming`), so the press's read is the open's
 *  cold, timed read, which the open waits on. */
export function cancelGatheredRowRead(client: QueryClient, row: InboxListRow | undefined): void {
  const queryKey = rowReadKey(row);
  if (queryKey === undefined) return;
  cancelGatheredFetch(client.getQueryCache().find({ exact: true, queryKey }));
}

/** The ask whose decision document reads `startInboxRowRead` sent for `row`: a question's own, and
 *  the cached answer of a Reply row's ask or of a Done row's that carries its dismissed thread. */
function documentAsk(client: QueryClient, row: InboxListRow | undefined): Ask | undefined {
  if (row?.kind === "ask") return row.ask;
  const opensDocument =
    row?.kind === "answered"
      ? row.answered.thread !== undefined
      : row?.kind === "thread" && row.thread.kind === "ask";
  const queryKey = rowReadKey(row);
  if (!opensDocument || queryKey === undefined) return undefined;
  return client.getQueryData<AskRead>(queryKey)?.ask;
}

/** The keys of the reads a press on `row` sends (`startInboxRowRead`) that a cancel can end: the
 *  row's own read, and a decision's issue and readiness reads, from its ask (`documentAsk`). */
function pressReadKeys(client: QueryClient, row: InboxListRow | undefined): QueryKey[] {
  const own = rowReadKey(row);
  const keys: QueryKey[] = own === undefined ? [] : [own];
  const ask = documentAsk(client, row);
  if (ask !== undefined && isDecisionAsk(ask)) {
    if (ask.issue_key !== null) keys.push(issueQuery(ask.issue_key).queryKey);
    keys.push(decisionReadinessQuery(ask.block_artifact.id, ask.block_id).queryKey);
  }
  return keys;
}

/** Cancels each read `startInboxRowRead` sent for `row`, the row a press leaves, that no view
 *  observes, and so aborts its request: the reads of a row a key stepped past, whose pane never
 *  drew, end as a pane's reads end when its last view leaves them (`pressReadKeys`). A read the
 *  press on `landing`, the row it lands on, sends as well is left to run: a cancel would revert a
 *  read that press then sends again, which its open waits on. A read another view sent is left to
 *  answer even where the press joined it: that view sent it without the signal, so a cancel would
 *  drop its answer while its request runs on. The registry's read of the sessions the row names is
 *  left out: one batch of it serves every reader of the registry (`startAgentStatesRead`). */
export function cancelLeftRowRead(
  client: QueryClient,
  row: InboxListRow | undefined,
  landing: InboxListRow | undefined
): void {
  const cache = client.getQueryCache();
  const landingReads = new Set(
    pressReadKeys(client, landing).map((queryKey) => cache.find({ exact: true, queryKey }))
  );
  for (const queryKey of pressReadKeys(client, row)) {
    const query = cache.find({ exact: true, queryKey });
    if (
      query === undefined ||
      landingReads.has(query) ||
      !pressFetches.has(query) ||
      query.getObserversCount() > 0
    ) {
      continue;
    }
    void query.cancel({ revert: true });
  }
}

/** Starts the pressed row's own cold read, a thread's or a Done row's ask's, and then the
 *  registry's read of every session the row names (an Agent row's session; a Reply row's, or a
 *  Done row's dismissed thread's, root and newest reply's authors and whoever deleted either; a
 *  question's asker, resolver and replies' authors), which the open's completion waits on; its
 *  body keeps the queries and their errors. A question comes with its facts in its row, so no
 *  read of it goes out here, and a decision question's document reads go out from those facts,
 *  its readiness read timed for the open. A decision block's ask opens its document's column from
 *  a Reply row, and from a Done row that carries its dismissed thread (`AnsweredPane`); that
 *  column's reads need the ask's block: they go out, untimed, from the ask's answer while
 *  `selected`, the Inbox's selection as it stands now (`PaneSelection.selectedNow`), is still the
 *  row, timed or not. */
export function startInboxRowRead(
  client: QueryClient,
  row: InboxListRow | undefined,
  open: InboxOpenTiming | undefined,
  selected: RefObject<string | undefined>
): void {
  if (row === undefined) return;
  if (row.kind === "ask") {
    startAgentStatesRead(client, { sessions: askSessions({ ask: row.ask, ...row.ask.thread }) });
    if (isDecisionAsk(row.ask)) startDecisionDocumentReads(client, row.ask, open);
    return;
  }
  const start = <T extends object, TKey extends QueryKey>(
    route: InboxPressRoute,
    build: (read: InboxOpenReader) => UseQueryOptions<T, Error, T, TKey>
  ) => {
    let queryHash: string;
    const options = client.defaultQueryOptions(
      build((request) => readInboxOpen(client, open, queryHash, true, request))
    );
    queryHash = options.queryHash;
    startPressRead(client, options, () => {
      if (open?.isCurrent() && !open.press.marked) {
        open.read = { hash: options.queryHash, route };
      }
    });
  };
  const startAskRead = (askId: string, opensDocument: boolean) => {
    const id = rowId(row);
    start(DISPATCH_TIMING_GET_ROUTES.ask, (read) =>
      inboxAskQuery(askId, read, ({ ask }) => {
        if (opensDocument && selected.current === id && ask.id === askId && isDecisionAsk(ask)) {
          startDecisionDocumentReads(client, ask);
        }
      })
    );
  };
  if (row.kind === "answered") {
    const { id, thread: dismissed } = row.answered;
    startAskRead(id, dismissed !== undefined);
    if (dismissed !== undefined) {
      startAgentStatesRead(client, { sessions: threadRowSessions(inboxThreadRow(dismissed)) });
    }
    return;
  }
  const thread = inboxThreadRow(row.thread);
  if (thread.kind === "agent") {
    start(DISPATCH_TIMING_GET_ROUTES.live, (read) => inboxAgentQuery(thread.session.id, read));
  } else if (thread.kind === "ask") {
    startAskRead(thread.thread_id, true);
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
  startAgentStatesRead(client, { sessions: threadRowSessions(thread) });
}
