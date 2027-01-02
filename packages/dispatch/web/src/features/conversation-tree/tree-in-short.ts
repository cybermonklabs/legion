import { useQuery } from "@tanstack/react-query";

import { type InShort, useInShort } from "../issue-page/InShortSection";
import { assembleTree } from "./assemble";
import { type ConversationPages, conversationTreeQuery } from "./useConversationTree";
import { verificationEntries } from "./views/tree-views";

export function treeChecks(
  read: ConversationPages
): readonly { readonly block: string | undefined }[] | undefined {
  if (read.pages.at(-1)?.cursor != null) return undefined;
  const tree = assembleTree(read.pages.flatMap((page) => page.nodes));
  const ids = new Set(verificationEntries(tree).flatMap((entry) => entry.checks));
  return [...ids].map((id) => ({ block: tree.rows.get(id)?.node.block_id }));
}

export function useTreeInShort(issueKey: string): InShort {
  const tree = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: false,
    select: treeChecks,
  });
  return useInShort(issueKey, tree.data);
}
