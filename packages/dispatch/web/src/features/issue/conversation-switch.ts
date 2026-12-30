import { useQuery } from "@tanstack/react-query";

import type { Artifact } from "../../api/types";
import {
  conversationAsked,
  conversationTreeDrawn,
  conversationViewsDrawn,
  holdsNodes,
  holdsRequirement,
  holdsSpecDocument,
  holdsWork,
  type TreeIssue,
  type TreeViewsDrawn,
  threadsShown,
  useStoredConversation,
  worksInTree,
} from "../conversation-tree/tree-here";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { conversationIsTree } from "../refs/page-routes";

export function keptConversationSwitch(search: string): string {
  return conversationIsTree(search) ? "?conversation=tree" : "";
}

export interface ConversationPage {
  readonly threads: boolean;
  readonly tree: boolean;
  readonly views: TreeViewsDrawn;
}

export function useConversationPage(
  issueKey: string,
  issue: TreeIssue | undefined,
  spec: Artifact | undefined,
  search: string
): ConversationPage {
  const asked = conversationAsked(search, useStoredConversation());
  const shown = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: false,
    select: holdsWork,
  }).data;
  const works = worksInTree(issue, shown);
  const filled = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: asked === "tree" && typeof issue?.parent === "string" && !works,
    select: holdsNodes,
  }).data;
  const tree = conversationTreeDrawn(asked, issue, works, filled);
  const specHeld = holdsSpecDocument(spec);
  const read = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: specHeld && (asked === "tree" || (asked === undefined && works)),
    refetchOnMount: false,
    refetchOnWindowFocus: false,
    select: holdsRequirement,
  });
  const failed = read.isError && read.data === undefined;
  return {
    threads: threadsShown(search, tree),
    tree,
    views: conversationViewsDrawn(asked, works, specHeld, read.data, failed),
  };
}

export function useThreadsRuledOut(search: string): boolean {
  const asked = conversationAsked(search, useStoredConversation());
  return !threadsShown(search, asked !== "today");
}
