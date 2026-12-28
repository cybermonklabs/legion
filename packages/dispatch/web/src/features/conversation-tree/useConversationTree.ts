import { type InfiniteData, useInfiniteQuery } from "@tanstack/react-query";
import { useEffect, useMemo } from "react";

import {
  type ConversationNode,
  type ConversationPage,
  conversationTreeKey,
  readConversationPage,
} from "./conversation-wire";

export const TREE_REFRESH_MS = 15_000;

export interface ConversationTreeRead {
  readonly nodes: readonly ConversationNode[];
  readonly first: ConversationPage | undefined;
  readonly loading: boolean;
  readonly error: Error | null;
  readonly morePages: boolean;
}

export function conversationTreeQuery(issueKey: string) {
  return {
    getNextPageParam: (last: ConversationPage) => last.cursor,
    initialPageParam: null as string | null,
    queryFn: ({ pageParam, signal }: { pageParam: string | null; signal: AbortSignal }) =>
      readConversationPage(issueKey, pageParam, signal),
    queryKey: conversationTreeKey(issueKey),
  };
}

export function useConversationTree(issueKey: string, visible: boolean): ConversationTreeRead {
  const read = useInfiniteQuery({
    ...conversationTreeQuery(issueKey),
    refetchInterval: visible ? TREE_REFRESH_MS : false,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: visible ? "always" : false,
  });
  const { fetchNextPage, hasNextPage, isFetchingNextPage, isError } = read;
  useEffect(() => {
    if (hasNextPage && !isFetchingNextPage && !isError) void fetchNextPage();
  }, [fetchNextPage, hasNextPage, isError, isFetchingNextPage]);
  const data: InfiniteData<ConversationPage, unknown> | undefined = read.data;
  const nodes = useMemo(() => data?.pages.flatMap((page) => page.nodes) ?? [], [data]);
  return {
    error: read.error,
    first: data?.pages[0],
    loading: read.isPending,
    morePages: hasNextPage,
    nodes,
  };
}
