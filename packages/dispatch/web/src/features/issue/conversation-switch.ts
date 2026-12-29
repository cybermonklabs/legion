import { useQuery } from "@tanstack/react-query";

import { holdsNodes, treeDrawn } from "../conversation-tree/tree-here";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { conversationIsTree } from "../refs/page-routes";

export function keptConversationSwitch(search: string): string {
  return conversationIsTree(search) ? "?conversation=tree" : "";
}

export function useConversationTreeShown(
  issueKey: string,
  parent: string | null | undefined,
  search: string
): boolean {
  const switched = conversationIsTree(search);
  const filled = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: switched && typeof parent === "string",
    select: holdsNodes,
  }).data;
  return treeDrawn(switched, parent, filled);
}
