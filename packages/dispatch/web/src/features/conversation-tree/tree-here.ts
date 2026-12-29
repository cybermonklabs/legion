import { useQuery } from "@tanstack/react-query";

import { issueQuery } from "../../api/queries";
import { parseIssuePath, routeIsConversationTree } from "../refs/page-routes";
import { conversationTreeKey } from "./conversation-wire";
import type { ConversationPages } from "./useConversationTree";

export function holdsNodes(read: ConversationPages): boolean {
  return read.pages.some((page) => page.nodes.length > 0);
}

export function treeDrawn(
  switched: boolean,
  parent: string | null | undefined,
  filled: boolean | undefined
): boolean {
  return switched && (typeof parent !== "string" || filled !== false);
}

export function useConversationTreeHere(pathname: string, search: string): boolean {
  const switched = routeIsConversationTree(pathname, search);
  const key = switched ? parseIssuePath(pathname, search)?.key : undefined;
  const parent = useQuery({
    ...issueQuery(key),
    enabled: false,
    select: (issue) => issue.parent,
  }).data;
  const filled = useQuery<ConversationPages, Error, boolean>({
    enabled: false,
    queryKey: conversationTreeKey(key ?? ""),
    select: holdsNodes,
  }).data;
  return treeDrawn(switched, parent, filled);
}
