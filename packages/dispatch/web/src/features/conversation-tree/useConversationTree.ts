import { type InfiniteData, useQuery } from "@tanstack/react-query";

import { ApiError } from "../../api/client";
import { type PageRead, usePageRead } from "../../api/page-error";
import { queryRetry } from "../../api/query-client";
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
  readonly page: PageRead;
  readonly readAt: number;
}

export class CursorsRefusedError extends Error {
  constructor(refusal: unknown) {
    super("Dispatch refused the cursor of every read of the tree.", { cause: refusal });
    this.name = "CursorsRefusedError";
  }
}

function invalidQuery(error: unknown): boolean {
  return error instanceof ApiError && error.status === 400 && error.code === "INVALID_QUERY";
}

export function treeRetry(failureCount: number, error: Error): boolean {
  return (
    !(error instanceof CursorsRefusedError) &&
    !invalidQuery(error) &&
    queryRetry(failureCount, error)
  );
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
      if (cursor === null || !invalidQuery(error)) throw error;
      if (restarts >= CURSOR_RESTARTS) throw new CursorsRefusedError(error);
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
  return {
    first: read.data?.pages[0],
    nodes: nodesOf(read.data),
    page: usePageRead(conversationTreeKey(issueKey), read),
    readAt: read.dataUpdatedAt,
  };
}
