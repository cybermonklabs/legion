import { useQuery } from "@tanstack/react-query";

import { type InShort, useInShort } from "../issue-page/InShortSection";
import { assembleTree } from "./assemble";
import { type ConversationPages, conversationTreeQuery } from "./useConversationTree";
import { verificationEntries } from "./views/tree-views";

/** The checks the Verification tab draws from the same read: each standing check under a
 *  requirement it serves, once. Undefined while a page of the tree is unread. */
export function treeChecks(
  read: ConversationPages
): readonly { readonly block: string | undefined }[] | undefined {
  if (read.pages.at(-1)?.cursor != null) return undefined;
  const tree = assembleTree(read.pages.flatMap((page) => page.nodes));
  const ids = new Set(verificationEntries(tree).flatMap((entry) => entry.checks));
  return [...ids].map((id) => ({ block: tree.rows.get(id)?.node.block_id }));
}

/** "In short" for the tree's issue, with the checks counted from the tree's own read. */
export function useTreeInShort(issueKey: string): InShort {
  const tree = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: false,
    select: treeChecks,
  });
  return useInShort(issueKey, tree.data);
}
