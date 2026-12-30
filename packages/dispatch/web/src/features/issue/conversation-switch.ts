import { useQuery } from "@tanstack/react-query";

import type { Artifact } from "../../api/types";
import {
  holdsNodes,
  holdsRequirement,
  holdsSpecDocument,
  type TreeViewsDrawn,
  treeDrawn,
  treeViewsDrawn,
} from "../conversation-tree/tree-here";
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

export function useTreeViewsDrawn(
  issueKey: string,
  spec: Artifact | undefined,
  search: string
): TreeViewsDrawn {
  const switched = conversationIsTree(search);
  const specHeld = holdsSpecDocument(spec);
  const read = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: switched && specHeld,
    refetchOnMount: false,
    refetchOnWindowFocus: false,
    select: holdsRequirement,
  });
  const failed = read.isError && read.data === undefined;
  return treeViewsDrawn(switched, specHeld, read.data, failed);
}
