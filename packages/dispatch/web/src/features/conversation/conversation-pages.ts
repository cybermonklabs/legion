import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { api, isNotOfferedYet } from "../../api/client";
import { pageRetry } from "../../api/query-client";
import type { IssueAskThreadRow } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { EVENT_FRESH } from "../refs/reference-target";
import {
  activityFrontier,
  CONVERSATION_PAGE_SIZE,
  conversationCommentsQuery,
  useCommentRows,
} from "./conversation-comments";

interface AskPage {
  readonly before: string | null;
  readonly remaining: number;
  readonly threads: readonly (IssueAskThreadRow & { readonly last_activity_at?: string })[] | null;
}

export const conversationAsksQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["asks", issueKey, "thread"],
    queryFn: async ({ pageParam }): Promise<AskPage> => {
      try {
        return await api.listAskThreads(issueKey, {
          before: pageParam ?? undefined,
          limit: CONVERSATION_PAGE_SIZE,
          state: "all",
          thread: "1",
        });
      } catch (error) {
        if (!isNotOfferedYet(error)) throw error;
        return {
          before: null,
          remaining: 0,
          threads: await api.listIssueAskThreads(issueKey, "all"),
        };
      }
    },
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
  });

export function newestFrontier(comments: string | undefined, asks: string | undefined) {
  if (comments === undefined) return asks;
  return asks === undefined || compareTimestamps(comments, asks) >= 0 ? comments : asks;
}

export function olderSource(
  comments: { readonly hasNextPage: boolean; readonly frontier: string | undefined },
  asks: { readonly hasNextPage: boolean; readonly frontier: string | undefined }
): "comments" | "asks" | undefined {
  if (!comments.hasNextPage) return asks.hasNextPage ? "asks" : undefined;
  if (!asks.hasNextPage || asks.frontier === undefined) return "comments";
  return newestFrontier(comments.frontier, asks.frontier) === comments.frontier
    ? "comments"
    : "asks";
}

export function useConversationThreadPages(issueKey: string) {
  const comments = useInfiniteQuery(conversationCommentsQuery(issueKey));
  const asks = useInfiniteQuery(conversationAsksQuery(issueKey));
  const commentRows = useCommentRows(comments.data);
  const askRows = useMemo(() => {
    const rows = new Map<string, IssueAskThreadRow>();
    for (const page of asks.data?.pages ?? []) {
      for (const ask of page.threads ?? []) {
        if (!rows.has(ask.id)) rows.set(ask.id, ask);
      }
    }
    return [...rows.values()];
  }, [asks.data]);
  const commentFrontier = activityFrontier(comments.data, false);
  const askFrontier = asks.hasNextPage
    ? asks.data?.pages.at(-1)?.threads?.at(-1)?.last_activity_at
    : undefined;
  const frontier = newestFrontier(
    comments.isFetchNextPageError ? undefined : commentFrontier,
    asks.isFetchNextPageError ? undefined : askFrontier
  );
  const next = olderSource(
    { hasNextPage: comments.hasNextPage, frontier: commentFrontier },
    { hasNextPage: asks.hasNextPage, frontier: askFrontier }
  );
  const olderRead = next === "asks" ? asks : comments;
  const { fetchNextPage, isFetchNextPageError, isFetchingNextPage } = olderRead;
  const isFetching = comments.isFetching || asks.isFetching;
  const loadOlder = useCallback(() => {
    if (next !== undefined && !isFetching) void fetchNextPage({ cancelRefetch: false });
  }, [fetchNextPage, isFetching, next]);
  return {
    asksFailed: asks.isError && !asks.isFetchNextPageError,
    askRows,
    commentsComplete: comments.data !== undefined && !comments.hasNextPage,
    commentsFailed: comments.isError && !comments.isFetchNextPageError,
    commentRows,
    frontier,
    hasOlder: next !== undefined,
    isFetchingNextPage,
    loadOlder,
    olderError: isFetchNextPageError,
    olderKind: next === "asks" ? "question" : "comment",
    olderLeft: olderRead.data?.pages.at(-1)?.remaining ?? 0,
    threadsFetched: asks.isFetched && comments.isFetched,
  };
}
