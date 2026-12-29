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
import { issueProject } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import { isDaemon } from "../dashboard/useWaitingItems";
import type { InboxListRow } from "../inbox/list-row";
import { askQuery, commentQuery, EVENT_FRESH, messageQuery } from "../refs/reference-target";
import {
  type IssueOfThreads,
  type IssueThreadSource,
  type IssueThreadStream,
  issueAskRow,
  issueThreadRow,
  mergeIssueThreads,
} from "./issue-thread-rows";
import type { ThreadsSection } from "./threads-view";

export const ISSUE_THREADS_PAGE = 50;

const EVERY_THREAD = "every";

interface MessageNarrowing {
  readonly author?: string;
  readonly person?: "none";
}

export const issueCommentThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", key, "threads", author === undefined ? EVERY_THREAD : { author }],
    queryFn: ({ pageParam }) =>
      api.listCommentThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const issueMessageThreadsQuery = (key: string, narrowing: MessageNarrowing = {}) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: [
      "issue-messages",
      key,
      "threads",
      narrowing.author === undefined && narrowing.person === undefined ? EVERY_THREAD : narrowing,
    ],
    queryFn: ({ pageParam }) =>
      api.listMessageThreads(key, {
        ...narrowing,
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export const issueAskThreadsQuery = (key: string, author?: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["asks", key, "threads", author === undefined ? EVERY_THREAD : { author }],
    queryFn: ({ pageParam }) =>
      api.listAskThreads(key, {
        author,
        before: pageParam ?? undefined,
        limit: ISSUE_THREADS_PAGE,
        thread: "1",
      }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export interface IssueThreadEntry {
  readonly row: InboxListRow;
  readonly thread: MyReplyRow;
}

export interface IssueThreadList {
  readonly error: boolean;
  readonly loadingMore: boolean;
  readonly moreFailed: boolean;
  readonly more: (() => void) | undefined;
  readonly pending: boolean;
  readonly retry: () => void;
  readonly rows: readonly IssueThreadEntry[];
  readonly waiting: number | undefined;
}

export function waitingRows(rows: readonly MyReplyRow[] | null, key: string): MyReplyRow[] {
  const project = issueProject(key);
  return (rows ?? []).filter((row) => row.unread && !isDaemon(row.root_author, project));
}

export function useIssueThreads(
  issue: IssueOfThreads,
  section: ThreadsSection,
  viewer: string | undefined
): IssueThreadList {
  const { key } = issue;
  const mine = section === "mine" ? viewer : undefined;
  const posts = section === "all" || mine !== undefined;
  const comments = useInfiniteQuery({ ...issueCommentThreadsQuery(key, mine), enabled: posts });
  const messages = useInfiniteQuery({
    ...issueMessageThreadsQuery(
      key,
      section === "agents" ? { person: "none" } : mine === undefined ? {} : { author: mine }
    ),
    enabled: posts || section === "agents",
  });
  const asks = useInfiniteQuery({ ...issueAskThreadsQuery(key, mine), enabled: posts });
  const marks = useQuery({ ...myRepliesOwnerQuery({ issue: key }), ...EVENT_FRESH });
  type PostRead = typeof comments | typeof messages | typeof asks;
  const reads: readonly PostRead[] =
    section === "waiting" ? [] : section === "agents" ? [messages] : [comments, messages, asks];
  const streams = useMemo((): IssueThreadStream[] | undefined => {
    if (section === "waiting" || (section === "mine" && mine === undefined)) return undefined;
    const messageStream: IssueThreadStream | undefined =
      messages.data === undefined
        ? undefined
        : {
            more: messages.hasNextPage,
            sources: messages.data.pages.flatMap((page) =>
              (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "message", row }))
            ),
          };
    if (section === "agents") return messageStream === undefined ? undefined : [messageStream];
    if (comments.data === undefined || messageStream === undefined || asks.data === undefined) {
      return undefined;
    }
    return [
      {
        more: comments.hasNextPage,
        sources: comments.data.pages.flatMap((page) =>
          (page.threads ?? []).map((row): IssueThreadSource => ({ kind: "comment", row }))
        ),
      },
      messageStream,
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
    mine,
    section,
  ]);
  const markRows = Array.isArray(marks.data) ? undefined : marks.data?.rows;
  const askRows = useMemo(
    () =>
      new Map(
        section === "waiting" || section === "agents"
          ? []
          : (asks.data?.pages ?? [])
              .flatMap((page) => page.threads ?? [])
              .map((ask) => [ask.id, issueAskRow(issue, ask)] as const)
      ),
    [asks.data, issue, section]
  );
  const merged = useMemo(():
    | { readonly next: readonly number[]; readonly rows: readonly IssueThreadEntry[] }
    | undefined => {
    if (section === "waiting") {
      return markRows === undefined
        ? undefined
        : {
            next: [],
            rows: waitingRows(markRows, key).map((thread) => ({
              row: { kind: "thread", thread },
              thread,
            })),
          };
    }
    if (streams === undefined) return undefined;
    const unread = new Map((markRows ?? []).map((row) => [row.thread_id, row]));
    const threads = mergeIssueThreads(issue, streams, unread);
    return {
      next: threads.next,
      rows: threads.rows.map((thread) => {
        const ask = askRows.get(thread.thread_id);
        return {
          row: ask === undefined ? { kind: "thread", thread } : { ask, kind: "ask" },
          thread,
        };
      }),
    };
  }, [askRows, issue, key, markRows, section, streams]);
  const next = merged?.next ?? [];
  const loadingMore = reads.some((read) => read.isFetchingNextPage);
  const moreFailed = !loadingMore && reads.some((read) => read.isFetchNextPageError);
  const failed =
    section === "waiting"
      ? marks.isError && marks.data === undefined
      : reads.some((read) => read.isError && read.data === undefined);
  return {
    error: failed,
    loadingMore,
    moreFailed,
    more:
      next.length === 0 || loadingMore
        ? undefined
        : () => {
            for (const index of next) void reads[index]?.fetchNextPage();
          },
    pending: merged === undefined && !failed,
    retry: () => {
      if (section === "waiting") void marks.refetch();
      for (const read of reads) if (read.isError) void read.refetch();
    },
    rows: merged?.rows ?? [],
    waiting: markRows === undefined ? undefined : waitingRows(markRows, key).length,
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
