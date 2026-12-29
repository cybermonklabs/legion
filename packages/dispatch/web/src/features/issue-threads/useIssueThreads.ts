import {
  infiniteQueryOptions,
  useInfiniteQuery,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import { useMemo } from "react";

import { ApiError, api } from "../../api/client";
import { myRepliesOwnerQuery } from "../../api/queries";
import { pageRetry } from "../../api/query-client";
import type { MyReplyRow } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { askQuery, commentQuery, EVENT_FRESH, messageQuery } from "../refs/reference-target";
import {
  type IssueOfThreads,
  type IssueThreadSource,
  type IssueThreadStream,
  issueThreadRow,
  mergeIssueThreads,
} from "./issue-thread-rows";

export const ISSUE_THREADS_PAGE = 50;

const EVERY_THREAD = "every";

export const issueCommentThreadsQuery = (key: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", key, "threads", EVERY_THREAD],
    queryFn: ({ pageParam }) =>
      api.listCommentThreads(key, { before: pageParam ?? undefined, limit: ISSUE_THREADS_PAGE }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const issueMessageThreadsQuery = (key: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["issue-messages", key, "threads", EVERY_THREAD],
    queryFn: ({ pageParam }) =>
      api.listMessageThreads(key, { before: pageParam ?? undefined, limit: ISSUE_THREADS_PAGE }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const issueAskThreadsQuery = (key: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["asks", key, "threads", EVERY_THREAD],
    queryFn: ({ pageParam }) =>
      api.listAskThreads(key, {
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
        thread: "1",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export interface IssueThreadList {
  readonly error: boolean;
  readonly loadingMore: boolean;
  readonly moreFailed: boolean;
  readonly more: (() => void) | undefined;
  readonly pending: boolean;
  readonly retry: () => void;
  readonly rows: readonly MyReplyRow[];
}

export function useIssueThreads(issue: IssueOfThreads): IssueThreadList {
  const { key } = issue;
  const comments = useInfiniteQuery(issueCommentThreadsQuery(key));
  const messages = useInfiniteQuery(issueMessageThreadsQuery(key));
  const asks = useInfiniteQuery(issueAskThreadsQuery(key));
  const marks = useQuery({ ...myRepliesOwnerQuery({ issue: key }), ...EVENT_FRESH });
  const reads = [comments, messages, asks] as const;
  const streams = useMemo((): IssueThreadStream[] | undefined => {
    if (comments.data === undefined || messages.data === undefined || asks.data === undefined) {
      return undefined;
    }
    return [
      {
        more: comments.hasNextPage,
        sources: comments.data.pages.flatMap((page) =>
          (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "comment", row }))
        ),
      },
      {
        more: messages.hasNextPage,
        sources: messages.data.pages.flatMap((page) =>
          (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "message", row }))
        ),
      },
      {
        more: asks.hasNextPage,
        sources: asks.data.pages.flatMap((page) =>
          (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "ask", row }))
        ),
      },
    ];
  }, [
    asks.data,
    asks.hasNextPage,
    comments.data,
    comments.hasNextPage,
    messages.data,
    messages.hasNextPage,
  ]);
  const markRows = Array.isArray(marks.data) ? undefined : marks.data?.rows;
  const merged = useMemo(() => {
    if (streams === undefined) return undefined;
    const unread = new Map((markRows ?? []).map((row) => [row.thread_id, row]));
    return mergeIssueThreads(issue, streams, unread);
  }, [issue, markRows, streams]);
  const loadingMore = reads.some((read) => read.isFetchingNextPage);
  const moreFailed = !loadingMore && reads.some((read) => read.isFetchNextPageError);
  const next = merged?.next ?? [];
  return {
    error: reads.some((read) => read.isError && read.data === undefined),
    loadingMore,
    moreFailed,
    more:
      next.length === 0 || loadingMore
        ? undefined
        : () => {
            for (const index of next) void reads[index]?.fetchNextPage();
          },
    pending: merged === undefined && !reads.some((read) => read.isError),
    retry: () => {
      for (const read of reads) if (read.isError) void read.refetch();
    },
    rows: merged?.rows ?? [],
  };
}

function newestAt(turns: readonly { readonly created_at: string }[]): string | undefined {
  return turns.reduce<string | undefined>(
    (latest, turn) =>
      latest === undefined || compareTimestamps(turn.created_at, latest) > 0
        ? turn.created_at
        : latest,
    undefined
  );
}

export type IssueThreadOpening =
  | { readonly kind: "elsewhere"; readonly issueKey: string; readonly thread: string }
  | { readonly kind: "failed" }
  | { readonly kind: "held"; readonly thread: string }
  | { readonly kind: "missing" }
  | { readonly kind: "opening" }
  | { readonly kind: "row"; readonly row: MyReplyRow };

function notFound(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 403 || error.status === 404);
}

function placed(
  issue: IssueOfThreads,
  found: { readonly id: string; readonly issueKey: string | null; readonly thread: string },
  row: () => MyReplyRow
): IssueThreadOpening {
  if (found.issueKey === null) return { kind: "missing" };
  if (found.issueKey !== issue.key) {
    return { issueKey: found.issueKey, kind: "elsewhere", thread: found.thread };
  }
  return found.thread === found.id
    ? { kind: "row", row: row() }
    : { kind: "held", thread: found.thread };
}

export function useIssueThread(
  issue: IssueOfThreads,
  id: string | undefined,
  listed: MyReplyRow | undefined
): IssueThreadOpening | undefined {
  const look = id !== undefined && listed === undefined;
  const [ask, comment, message] = useQueries({
    queries: [
      { ...askQuery(id), enabled: look, retry: false },
      { ...commentQuery(id), enabled: look, retry: false },
      { ...messageQuery(issue.key, id), enabled: look, retry: false },
    ],
  });
  if (id === undefined) return undefined;
  if (listed !== undefined) return { kind: "row", row: listed };
  if (comment.data !== undefined) {
    const { comment: root, replies } = comment.data;
    return placed(
      issue,
      { id, issueKey: root.issue_key, thread: root.ask_id ?? root.reply_to ?? root.id },
      () =>
        issueThreadRow(issue, {
          kind: "comment",
          row: {
            comment: root,
            last_activity_at: newestAt([root, ...(replies ?? [])]) ?? root.created_at,
            replies,
          },
        })
    );
  }
  if (message.data !== undefined) {
    const { message: root, replies } = message.data;
    return placed(
      issue,
      { id, issueKey: root.issue_key, thread: root.in_reply_to ?? root.id },
      () =>
        issueThreadRow(issue, {
          kind: "message",
          row: {
            last_activity_at: newestAt([root, ...(replies ?? [])]) ?? root.created_at,
            message: root,
            replies,
          },
        })
    );
  }
  if (ask.data !== undefined) {
    const { ask: root, ...thread } = ask.data;
    return placed(issue, { id, issueKey: root.issue_key, thread: root.id }, () =>
      issueThreadRow(issue, {
        kind: "ask",
        row: {
          ...root,
          last_activity_at: newestAt([root, ...(thread.replies ?? [])]) ?? root.created_at,
          thread,
        },
      })
    );
  }
  const reads = [ask, comment, message];
  if (reads.some((read) => !read.isError)) return { kind: "opening" };
  return reads.every((read) => notFound(read.error)) ? { kind: "missing" } : { kind: "failed" };
}
