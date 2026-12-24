import {
  hashKey,
  type QueryKey,
  type QueryStatus,
  queryOptions,
  type UseQueryResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { api, isRefusal } from "../../../api/client";
import { queryRetry } from "../../../api/query-client";
import { askQuery, commentQuery, EVENT_FRESH } from "../../refs/reference-target";
import { quoteOf, type ThreadRecord, type ThreadSource, threadRecords } from "./thread-records";

export type ThreadLookup =
  | { readonly kind: "held" }
  | { readonly kind: "reading" }
  | {
      readonly kind: "found";
      readonly record: ThreadRecord;
      readonly thread: readonly ThreadRecord[];
    }
  | { readonly kind: "missing" }
  | { readonly kind: "failed"; readonly retry: () => void };

const RECORD_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function lookupRetry(failureCount: number, error: unknown): boolean {
  return !isRefusal(error) && queryRetry(failureCount, error);
}

interface LookupQuery {
  readonly state: {
    readonly data: unknown;
    readonly error: unknown;
    readonly status: QueryStatus;
  };
}

function settledRead(query: LookupQuery): boolean {
  const { data, error, status } = query.state;
  return status === "error" && (isRefusal(error) || data === undefined);
}

const messageThreadQuery = (key: string, id: string | undefined) =>
  queryOptions({
    queryFn: () => api.getMessageThread(id ?? ""),
    queryKey: ["issue-message", key, "thread", id],
  });

export function useThreadLookup(
  issueKey: string,
  id: string | undefined,
  held: boolean | undefined,
  entryKind?: "ask" | "comment" | "message"
): ThreadLookup {
  const named = id !== undefined && RECORD_ID.test(id) ? id.toLowerCase() : undefined;
  const asked = named !== undefined && held === false;
  const lookup = {
    ...EVENT_FRESH,
    enabled: (query: LookupQuery) => asked && !settledRead(query),
    retry: lookupRetry,
  };
  const askRead = askQuery(named);
  const commentRead = commentQuery(named);
  const messageRead = messageThreadQuery(issueKey, named);
  const ask = useQuery({
    ...askRead,
    ...lookup,
    enabled: entryKind === undefined || entryKind === "ask" ? lookup.enabled : false,
  });
  const comment = useQuery({
    ...commentRead,
    ...lookup,
    enabled: entryKind === undefined || entryKind === "comment" ? lookup.enabled : false,
  });
  const message = useQuery({
    ...messageRead,
    ...lookup,
    enabled: entryKind === undefined || entryKind === "message" ? lookup.enabled : false,
  });
  const reply =
    entryKind === undefined || entryKind === "comment" ? comment.data?.comment : undefined;
  const followsReply =
    reply !== undefined &&
    reply.issue_key === issueKey &&
    (entryKind === "comment" || quoteOf(reply) !== undefined);
  const head =
    followsReply && reply.reply_to !== null && reply.ask_id === null ? reply.reply_to : undefined;
  const replyAsk =
    followsReply && reply.ask_id !== null && reply.reply_to === null ? reply.ask_id : undefined;
  const threadRead = commentQuery(head);
  const thread = useQuery({
    ...threadRead,
    ...lookup,
    enabled: (query: LookupQuery) => asked && head !== undefined && !settledRead(query),
  });
  const askThreadRead = askQuery(replyAsk);
  const askThread = useQuery({
    ...askThreadRead,
    ...lookup,
    enabled: (query: LookupQuery) => asked && replyAsk !== undefined && !settledRead(query),
  });
  const answers: readonly Answer[] = [
    ...(entryKind === undefined || entryKind === "ask"
      ? [answerOf(ask, askRead.queryKey, ask.data?.ask.issue_key)]
      : []),
    ...(entryKind === undefined || entryKind === "comment"
      ? [
          answerOf(
            comment,
            commentRead.queryKey,
            reply?.reply_to === null && reply.ask_id === null ? reply.issue_key : null
          ),
        ]
      : []),
    ...(entryKind === undefined || entryKind === "message"
      ? [answerOf(message, messageRead.queryKey, message.data?.message.issue_key)]
      : []),
    ...(head === undefined
      ? []
      : [answerOf(thread, threadRead.queryKey, thread.data?.comment.issue_key)]),
    ...(replyAsk === undefined
      ? []
      : [answerOf(askThread, askThreadRead.queryKey, askThread.data?.ask.issue_key)]),
  ];
  const queryClient = useQueryClient();
  const forgotten =
    held === true ? answers.filter((answer) => answer.failed && answer.source === undefined) : [];
  const resetKeys = useRef(new Set<string>());
  useEffect(() => {
    if (held !== true) resetKeys.current.clear();
    for (const { queryKey } of forgotten) {
      const hash = hashKey(queryKey);
      if (resetKeys.current.has(hash)) continue;
      resetKeys.current.add(hash);
      void queryClient.resetQueries({ exact: true, queryKey });
    }
  });
  if (named === undefined) return { kind: "missing" };
  if (held === true) return { kind: "held" };

  for (const answer of answers) {
    if (answer.source === undefined || answer.issue !== issueKey) continue;
    const records = threadRecords(answer.source);
    const record = records.find(
      (one) =>
        one.id === named ||
        (entryKind !== undefined && one.replies.some((entry) => entry.id === named))
    );
    if (record !== undefined) return { kind: "found", record, thread: records };
  }
  if (answers.some((answer) => answer.out)) return { kind: "reading" };
  const failed = answers.filter((answer) => answer.failed);
  if (failed.length === 0) return { kind: "missing" };
  return {
    kind: "failed",
    retry: () => {
      for (const answer of failed) answer.retry();
    },
  };
}

interface Answer {
  readonly queryKey: QueryKey;
  readonly source: ThreadSource | undefined;
  readonly issue: string | null | undefined;
  readonly out: boolean;
  readonly failed: boolean;
  readonly retry: () => void;
}

function answerOf(
  read: UseQueryResult<ThreadSource>,
  queryKey: QueryKey,
  issue: string | null | undefined
): Answer {
  return {
    failed: read.isError && !isRefusal(read.error),
    issue,
    out: read.isPending,
    queryKey,
    retry: () => void read.refetch(),
    source: read.data,
  };
}
