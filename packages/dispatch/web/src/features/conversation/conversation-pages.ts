import {
  type InfiniteData,
  infiniteQueryOptions,
  queryOptions,
  replaceEqualDeep,
  skipToken,
  useInfiniteQuery,
} from "@tanstack/react-query";
import { useCallback, useEffect, useMemo } from "react";
import { api, isNotOfferedYet } from "../../api/client";
import { pageRetry } from "../../api/query-client";
import type { IssueAskThreadRow } from "../../api/types";
import { conversationItemId } from "../issue/pins";
import { EVENT_FRESH } from "../refs/reference-target";
import { pageStorage, readEntry, shape } from "../writes/tab-storage";
import {
  activityFrontier,
  CONVERSATION_PAGE_SIZE,
  conversationCommentsQuery,
  isConversationOrderNotOffered,
  useCommentRows,
} from "./conversation-comments";
import {
  type ConversationFilter,
  type ConversationPosition,
  compareConversationPositions,
} from "./conversation-model";

type AskThread = IssueAskThreadRow & {
  readonly last_activity_at?: string;
  readonly carried?: true;
};

interface AskPage {
  readonly before: string | null;
  readonly remaining: number;
  readonly threads: readonly AskThread[] | null;
  readonly whole?: true;
}

function shareAskPages(previous: unknown, next: unknown): unknown {
  const before = previous as InfiniteData<AskPage> | undefined;
  const incoming = next as InfiniteData<AskPage>;
  const whole = incoming.pages.find((page) => page.whole);
  const after = whole === undefined ? incoming : { pageParams: [null], pages: [whole] };
  const last = after.pages.at(-1);
  if (before === undefined || last === undefined || before === after) return after;

  const present = new Set<string>();
  for (const page of after.pages) {
    for (const ask of page.threads ?? []) {
      if (!ask.carried) present.add(ask.id);
    }
  }
  const carried = new Map<string, AskThread>();
  for (const page of before.pages) {
    for (const ask of page.threads ?? []) {
      if (!present.has(ask.id)) carried.set(ask.id, ask.carried ? ask : { ...ask, carried: true });
    }
  }

  const pages = after.pages.map((page, index) => {
    const held = page.threads ?? [];
    const fresh = held.some((ask) => ask.carried) ? held.filter((ask) => !ask.carried) : held;
    if (index === after.pages.length - 1 && carried.size > 0) {
      return { ...page, threads: [...fresh, ...carried.values()] };
    }
    return fresh === held ? page : { ...page, threads: fresh };
  });
  return replaceEqualDeep(before, { ...after, pages });
}

export const conversationAskThreadsKey = (issueKey: string) =>
  ["asks", issueKey, "threads", { view: "conversation" }] as const;

export const conversationUnreadQuery = (
  issueKey: string,
  since: string | undefined,
  filter: ConversationFilter
) =>
  queryOptions({
    ...EVENT_FRESH,
    queryKey: ["comments", issueKey, "conversation-unread", since, filter],
    queryFn:
      since === undefined
        ? skipToken
        : () =>
            api.get(
              "/api/v1/issues/{key}/conversation-unread",
              { key: issueKey },
              { since, filter }
            ),
  });

export const conversationAsksQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: conversationAskThreadsKey(issueKey),
    queryFn: async ({ pageParam }): Promise<AskPage> => {
      try {
        return await api.listAskThreads(issueKey, {
          before: pageParam ?? undefined,
          limit: CONVERSATION_PAGE_SIZE,
          order: "conversation",
          state: "all",
          thread: "1",
        });
      } catch (error) {
        if (!isNotOfferedYet(error) && !isConversationOrderNotOffered(error)) throw error;
        return {
          before: null,
          remaining: 0,
          threads: await api.listIssueAskThreads(issueKey, "all"),
          whole: true,
        };
      }
    },
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
    structuralSharing: shareAskPages,
  });

export function newestFrontier(
  comments: ConversationPosition | undefined,
  asks: ConversationPosition | undefined
) {
  if (comments === undefined) return asks;
  return asks === undefined || compareConversationPositions(comments, asks) <= 0 ? comments : asks;
}

export function olderSource(
  comments: { readonly hasNextPage: boolean; readonly frontier: ConversationPosition | undefined },
  asks: { readonly hasNextPage: boolean; readonly frontier: ConversationPosition | undefined }
): "comments" | "asks" | undefined {
  if (!comments.hasNextPage) return asks.hasNextPage ? "asks" : undefined;
  if (!asks.hasNextPage || asks.frontier === undefined) return "comments";
  return newestFrontier(comments.frontier, asks.frontier) === comments.frontier
    ? "comments"
    : "asks";
}

function unconfirmedParentsName(issueKey: string, login: string): string {
  return `dispatch.conversation.unconfirmed-parents.${encodeURIComponent(login)}.${issueKey}`;
}

function unconfirmedParentsRead(name: string): readonly string[] {
  const storage = pageStorage();
  if (storage === undefined) return [];
  const held = readEntry(storage, name);
  return shape.array(shape.string)(held) ? held : [];
}

function unconfirmedParentsWrite(name: string, ids: readonly string[]): void {
  const storage = pageStorage();
  try {
    if (ids.length === 0) storage?.removeItem(name);
    else storage?.setItem(name, JSON.stringify(ids));
  } catch {}
}

export function useConversationThreadPages(issueKey: string, login: string | undefined) {
  const storageName = login === undefined ? undefined : unconfirmedParentsName(issueKey, login);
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
  const lastAskPage = asks.hasNextPage ? asks.data?.pages.at(-1)?.threads : undefined;
  let lastAsk: AskThread | undefined;
  if (lastAskPage) {
    for (let index = lastAskPage.length - 1; index >= 0; index -= 1) {
      const ask = lastAskPage[index];
      if (ask !== undefined && !ask.carried) {
        lastAsk = ask;
        break;
      }
    }
  }
  const askFrontier =
    lastAsk?.last_activity_at === undefined
      ? undefined
      : { at: lastAsk.last_activity_at, id: conversationItemId("ask", lastAsk.id) };
  const pages = comments.data;
  const carriedIds = useMemo(() => {
    if (pages === undefined) return new Set<string>();
    const unconfirmed = new Set(storageName === undefined ? [] : unconfirmedParentsRead(storageName));
    const carried = new Set<string>();
    const answered = new Set<string>();
    for (const page of pages?.pages ?? []) {
      for (const row of page.threads ?? []) {
        const ids = [row.comment.id, ...(row.replies ?? []).map((reply) => reply.id)];
        for (const id of ids) (row.carried ? carried : answered).add(id);
      }
    }
    for (const id of answered) unconfirmed.delete(id);
    for (const id of carried) {
      if (comments.hasNextPage || unconfirmed.has(id)) unconfirmed.add(id);
    }
    return unconfirmed;
  }, [comments.hasNextPage, pages, storageName]);
  useEffect(() => {
    if (pages === undefined || storageName === undefined) return;
    unconfirmedParentsWrite(storageName, [...carriedIds].sort());
  }, [carriedIds, pages, storageName]);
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
    carriedIds,
    commentsComplete: comments.data !== undefined && !comments.hasNextPage,
    commentsFailed: comments.isError && !comments.isFetchNextPageError,
    commentRows,
    frontier,
    hasOlder: next !== undefined,
    isFetchingNextPage,
    loadOlder,
    olderBusy: isFetching,
    olderError: isFetchNextPageError,
    olderKind: next === "asks" ? "question" : "comment",
    olderLeft: olderRead.data?.pages.at(-1)?.remaining ?? 0,
    threadsFetched: asks.isFetched && comments.isFetched,
    unreadFrontier: newestFrontier(commentFrontier, askFrontier)?.at,
  };
}
