import type { InfiniteData, QueryClient } from "@tanstack/react-query";

import { isRemoved } from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  type ConversationNode,
  type ConversationPage,
  type NodeOperationResult,
  nodeAddress,
} from "./conversation-wire";

export type NodePatch = (node: ConversationNode) => ConversationNode;

export function patchRead(
  client: QueryClient,
  issueKey: string,
  patches: ReadonlyMap<string, NodePatch>
): void {
  const queryKey = conversationTreeKey(issueKey);
  const updatedAt = client.getQueryState(queryKey)?.dataUpdatedAt;
  client.setQueryData<InfiniteData<ConversationPage, string | null>>(
    queryKey,
    (data) =>
      data === undefined
        ? data
        : {
            ...data,
            pages: data.pages.map((page) => ({
              ...page,
              nodes: page.nodes.map((node) => patches.get(nodeAddress(node))?.(node) ?? node),
            })),
          },
    { updatedAt }
  );
}

export function applyAnswer(
  client: QueryClient,
  issueKey: string,
  results: readonly NodeOperationResult[],
  texts: ReadonlyMap<string, string>
): void {
  patchRead(
    client,
    issueKey,
    new Map(
      results.map((result) => {
        const text = texts.get(result.address);
        const patch: NodePatch = (node) =>
          Number(node.revision) > Number(result.revision)
            ? node
            : {
                ...node,
                revision: result.revision,
                state:
                  result.state === "gone"
                    ? isRemoved(node.state)
                      ? node.state
                      : "rejected"
                    : result.state,
                ...(text === undefined ? {} : { text, text_tree: undefined }),
              };
        return [result.address, patch];
      })
    )
  );
}
