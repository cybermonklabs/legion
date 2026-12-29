import { type InfiniteData, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { ApiError } from "../../api/client";
import { queryRetry } from "../../api/query-client";
import {
  type ConversationNode,
  type ConversationPage,
  conversationTreeKey,
  readConversationPage,
} from "./conversation-wire";

export const TREE_REFRESH_MS = 15_000;

export const CURSOR_RESTARTS = 3;

export type ConversationPages = InfiniteData<ConversationPage, string | null>;

export interface ConversationTreeRead {
  readonly nodes: readonly ConversationNode[];
  readonly first: ConversationPage | undefined;
  readonly loading: boolean;
  readonly error: Error | null;
  readonly retrying: boolean;
  retry(): void;
}

function invalidQuery(error: unknown): boolean {
  return error instanceof ApiError && error.status === 400 && error.code === "INVALID_QUERY";
}

export function treeRetry(failureCount: number, error: Error): boolean {
  return !invalidQuery(error) && queryRetry(failureCount, error);
}

export async function readWholeTree(
  issueKey: string,
  signal: AbortSignal
): Promise<ConversationPages> {
  for (let restarts = 0; ; restarts += 1) {
    const pages: ConversationPage[] = [];
    const pageParams: (string | null)[] = [];
    let cursor: string | null = null;
    try {
      do {
        const page = await readConversationPage(issueKey, cursor, signal);
        pages.push(page);
        pageParams.push(cursor);
        cursor = page.cursor ?? null;
      } while (cursor !== null);
      return { pageParams, pages };
    } catch (error) {
      if (cursor === null || !invalidQuery(error) || restarts >= CURSOR_RESTARTS) throw error;
    }
  }
}

export function conversationTreeQuery(issueKey: string) {
  return {
    queryFn: ({ signal }: { signal: AbortSignal }) => readWholeTree(issueKey, signal),
    queryKey: conversationTreeKey(issueKey),
    retry: treeRetry,
  };
}

export function useConversationTree(issueKey: string, visible: boolean): ConversationTreeRead {
  const read = useQuery({
    ...conversationTreeQuery(issueKey),
    refetchInterval: visible ? TREE_REFRESH_MS : false,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: visible ? "always" : false,
  });
  const { data, refetch } = read;
  const nodes = useMemo(() => data?.pages.flatMap((page) => page.nodes) ?? [], [data]);
  return {
    error: read.error,
    first: data?.pages[0],
    loading: read.isPending,
    nodes,
    retry: () => void refetch(),
    retrying: read.isFetching,
  };
}
