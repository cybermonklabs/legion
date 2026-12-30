import { useQuery } from "@tanstack/react-query";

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
  const child = switched && typeof parent === "string";
  const read = useQuery({ ...conversationTreeQuery(issueKey), enabled: child });
  if (!switched) return false;
  if (!child || read.data === undefined) return true;
  return read.data.pages.some((page) => page.nodes.length > 0);
}
