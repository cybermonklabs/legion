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

export function useInboxAskRead(threadId: string) {
  const options = inboxAskQuery(threadId);
  const { open, read } = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.ask);
  const thread = useQuery(inboxAskQuery(threadId, read));
  return { open, thread };
}

interface Byline {
  readonly author: Actor;
  readonly deleted_by: Actor | null;
}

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

const commentSessions = (read: CommentRead) =>
  postSessions([read.comment, ...(read.replies ?? [])]);

const messageSessions = (read: MessageRead) =>
  postSessions([read.message, ...(read.replies ?? [])]);

const askSessions = ({
  ask,
  replies,
}: Pick<AskRead, "ask"> & { readonly replies?: AskRead["replies"] }) =>
  postSessions(replies ?? [], [ask.author, ask.resolution?.actor]);

const threadRowSessions = (thread: MyReplyThreadRow | MyReplyAgentRow) =>
  thread.kind === "agent"
    ? [thread.session.id]
    : postSessions(
        [],
        [thread.root_author, thread.deleted_by, thread.reply.author, thread.reply.deleted_by]
      );

function namingSessions<T>(client: QueryClient, answer: T, sessions: readonly string[]): T {
  startAgentStatesRead(client, { sessions });
  return answer;
}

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

const pressFetches = new WeakMap<object, Promise<unknown>>();

export function startPressRead<T, TKey extends QueryKey>(
  client: QueryClient,
  query: UseQueryOptions<T, Error, T, TKey>,
  beforeFetch?: () => void
): void {
  const options = client.defaultQueryOptions(query);
  const before = client.getQueryState(options.queryKey);
  if (before !== undefined && (before.data !== undefined || before.fetchStatus !== "idle")) return;
  beforeFetch?.();
  const cached = client.getQueryCache().build(client, options);
  const sent = cached.fetch(options);
  pressFetches.set(cached, sent);
  const settled = () => {
    if (pressFetches.get(cached) === sent) pressFetches.delete(cached);
  };
  void sent.then(settled, settled);
}

function startDecisionDocumentReads(
  client: QueryClient,
  ask: Pick<Ask, "issue_key"> & AskDecisionBlock,
  open?: InboxOpenTiming
): void {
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

export function cancelGatheredRowRead(client: QueryClient, row: InboxListRow | undefined): void {
  const queryKey = rowReadKey(row);
  if (queryKey === undefined) return;
  cancelGatheredFetch(client.getQueryCache().find({ exact: true, queryKey }));
}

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
