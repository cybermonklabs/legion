import { type InfiniteData, useQuery } from "@tanstack/react-query";
import { useCallback } from "react";

import { ApiError, isInvalidQuery } from "../../api/client";
import { queryRetry, useFailedRead } from "../../api/query-client";
import { sameRead } from "../../api/read-purpose";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  type ConversationNode,
  type ConversationPage,
  readConversationPage,
} from "./conversation-wire";

export const CURSOR_RESTARTS = 3;

export type ConversationPages = InfiniteData<ConversationPage, string | null>;

export interface ConversationTreeRead {
  readonly nodes: readonly ConversationNode[];
  readonly first: ConversationPage | undefined;
  readonly loading: boolean;
  readonly readAt: number;
  readonly error: Error | null;
  readonly refreshError: Error | undefined;
  readonly retrying: boolean;
  retry(): void;
}

export class StalePlaceError extends ApiError {}

export function treeReadError(error: Error | undefined): Error | undefined {
  return error instanceof StalePlaceError ? undefined : error;
}

function refusesTheQuery(error: unknown): error is ApiError {
  return (
    isInvalidQuery(error) ||
    (error instanceof ApiError && error.status === 400 && error.code === "PAGE_TOKEN_INVALID")
  );
}

export function treeRetry(failureCount: number, error: Error): boolean {
  return !refusesTheQuery(error) && queryRetry(failureCount, error);
}

export async function readWholeTree(
  issueKey: string,
  signal: AbortSignal
): Promise<ConversationPages> {
  const same = sameRead();
  const readPage = (at: string | null) => same(() => readConversationPage(issueKey, at, signal));
  for (let restarts = 0; ; restarts += 1) {
    const pages: ConversationPage[] = [];
    const pageParams: (string | null)[] = [];
    let cursor: string | null = null;
    try {
      do {
        const page = await readPage(cursor);
        pages.push(page);
        pageParams.push(cursor);
        cursor = page.cursor ?? null;
      } while (cursor !== null);
      return { pageParams, pages };
    } catch (error) {
      if (cursor === null || !refusesTheQuery(error)) throw error;
      if (restarts >= CURSOR_RESTARTS) throw new StalePlaceError(error.status, error.body);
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

const NO_NODES: readonly ConversationNode[] = [];

const NODES = new WeakMap<ConversationPages, readonly ConversationNode[]>();

function nodesOf(data: ConversationPages | undefined): readonly ConversationNode[] {
  if (data === undefined) return NO_NODES;
  const known = NODES.get(data);
  if (known !== undefined) return known;
  const nodes = data.pages.flatMap((page) => page.nodes);
  NODES.set(data, nodes);
  return nodes;
}

export function useConversationTree(issueKey: string, visible: boolean): ConversationTreeRead {
  const read = useQuery({
    ...conversationTreeQuery(issueKey),
    refetchOnWindowFocus: visible ? "always" : false,
  });
  const { data, refetch } = read;
  const nodes = nodesOf(data);
  const failed = useFailedRead(conversationTreeKey(issueKey))?.error;
  const retry = useCallback(() => void refetch(), [refetch]);
  return {
    error: read.error ?? (data === undefined && read.isFetching ? (failed ?? null) : null),
    first: data?.pages[0],
    loading: read.isPending,
    nodes,
    readAt: read.dataUpdatedAt,
    refreshError: data === undefined ? undefined : failed,
    retry,
    retrying: read.isFetching,
  };
}
