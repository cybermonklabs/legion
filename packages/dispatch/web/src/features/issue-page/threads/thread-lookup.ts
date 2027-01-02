import {
  hashKey,
  type QueryKey,
  type QueryStatus,
  type UseQueryResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
import { api, isRefusal } from "../../../api/client";
import { type RowAnswer, useRowAnswer } from "../../../api/page-error";
=======
import { isRefusal } from "../../../api/client";
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
import { queryRetry } from "../../../api/query-client";
import { useRowReads } from "../../../hooks/row-reads";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { askQuery, commentQuery } from "../../refs/reference-target";
import { quoteOf, type ThreadRecord, type ThreadSource, threadRecords } from "./thread-records";

export type ThreadLookup =
  | { readonly kind: "held" }
  | { readonly kind: "reading" }
  | {
      readonly kind: "found";
      readonly record: ThreadRecord;
      readonly thread: readonly ThreadRecord[];
    }
  | { readonly hashes: readonly string[]; readonly kind: "missing" }
  | {
      readonly hashes: readonly string[];
      readonly kind: "failed";
      readonly error?: unknown;
      readonly failures: number;
      readonly retry: () => void;
      readonly retrying: boolean;
    };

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

export function useThreadLookup(
  issueKey: string,
  id: string | undefined,
  held: boolean | undefined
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
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  const messageRead = messageThreadQuery(issueKey, named);
  const ask = useRowAnswer(askRead.queryKey, useQuery({ ...askRead, ...lookup }));
  const comment = useRowAnswer(commentRead.queryKey, useQuery({ ...commentRead, ...lookup }));
  const message = useRowAnswer(messageRead.queryKey, useQuery({ ...messageRead, ...lookup }));
=======
  const ask = useQuery({ ...askRead, ...lookup });
  const comment = useQuery({ ...commentRead, ...lookup });
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const reply = comment.data?.comment;
  const quotedReply =
    reply !== undefined && reply.issue_key === issueKey && quoteOf(reply) !== undefined;
  const head =
    quotedReply && reply.reply_to !== null && reply.ask_id === null ? reply.reply_to : undefined;
  const replyAsk =
    quotedReply && reply.ask_id !== null && reply.reply_to === null ? reply.ask_id : undefined;
  const threadRead = commentQuery(head);
  const thread = useRowAnswer(
    threadRead.queryKey,
    useQuery({
      ...threadRead,
      ...lookup,
      enabled: (query: LookupQuery) => asked && head !== undefined && !settledRead(query),
    })
  );
  const askThreadRead = askQuery(replyAsk);
  const askThread = useRowAnswer(
    askThreadRead.queryKey,
    useQuery({
      ...askThreadRead,
      ...lookup,
      enabled: (query: LookupQuery) => asked && replyAsk !== undefined && !settledRead(query),
    })
  );
  const answers: readonly Answer[] = [
    answerOf(ask, askRead.queryKey, ask.data?.ask.issue_key),
    answerOf(
      comment,
      commentRead.queryKey,
      reply?.reply_to === null && reply.ask_id === null ? reply.issue_key : null
    ),
    ...(head === undefined
      ? []
      : [answerOf(thread, threadRead.queryKey, thread.data?.comment.issue_key)]),
    ...(replyAsk === undefined
      ? []
      : [answerOf(askThread, askThreadRead.queryKey, askThread.data?.ask.issue_key)]),
  ];
  useRowReads(
    asked ? answers.flatMap(({ queryKey, source }) => (source === undefined ? [] : [queryKey])) : []
  );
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
  const [retried, setRetried] = useState<string>();
  const out = answers.some((answer) => answer.out);
  if (retried !== undefined && (retried !== named || !out)) setRetried(undefined);
  if (named === undefined) return { hashes: [], kind: "missing" };
  if (held === true) return { kind: "held" };

  for (const answer of answers) {
    if (answer.source === undefined || answer.issue !== issueKey) continue;
    const records = threadRecords(answer.source);
    const record = records.find((one) => one.id === named);
    if (record !== undefined) return { kind: "found", record, thread: records };
  }
  const failures = answers.reduce((count, answer) => count + answer.failures, 0);
  const hashes = answers.map(({ queryKey }) => hashKey(queryKey));
  if (out) {
    return retried === named
      ? { failures, hashes, kind: "failed", retry: () => undefined, retrying: true }
      : { kind: "reading" };
  }
  const failed = answers.filter((answer) => answer.failed);
  if (failed.length === 0) return { hashes, kind: "missing" };
  return {
    error: failed[0]?.error,
    failures,
    hashes,
    kind: "failed",
    retry: () => {
      setRetried(named);
      for (const answer of failed) answer.retry();
    },
    retrying: false,
  };
}

interface Answer {
  readonly queryKey: QueryKey;
  readonly source: ThreadSource | undefined;
  readonly issue: string | null | undefined;
  readonly out: boolean;
  readonly error: unknown;
  readonly failed: boolean;
  readonly failures: number;
  readonly retry: () => void;
}

function answerOf(
  read: RowAnswer<UseQueryResult<ThreadSource>>,
  queryKey: QueryKey,
  issue: string | null | undefined
): Answer {
  return {
    error: read.error,
    failed: read.isError && !isRefusal(read.error),
    failures: read.errorUpdateCount,
    issue,
    out: read.isPending,
    queryKey,
    retry: () => void read.refetch(),
    source: read.data,
  };
}
