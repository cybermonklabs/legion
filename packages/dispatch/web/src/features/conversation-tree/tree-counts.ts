import { useQuery } from "@tanstack/react-query";

import { EVENT_FRESH } from "../refs/reference-queries";
import { assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import type { TreeViewsDrawn } from "./tree-here";
import { type ConversationPages, conversationTreeQuery } from "./useConversationTree";
import { specGroups, verificationEntries } from "./views/tree-views";

export interface TreeCounts {
  readonly spec: number;
  readonly verification: number;
}

export function treeCounts(nodes: readonly ConversationNode[]): TreeCounts {
  const tree = assembleTree(nodes);
  const checks = new Set(verificationEntries(tree).flatMap((entry) => entry.checks));
  return {
    spec: specGroups(tree).reduce((sum, group) => sum + group.requirements.length, 0),
    verification: checks.size,
  };
}

export function treeCountsOf(read: ConversationPages): TreeCounts {
  return treeCounts(read.pages.flatMap((page) => page.nodes));
}

export const drawsTree = (views: TreeViewsDrawn): boolean => views === "tree" || views === "both";
export const drawsWritten = (views: TreeViewsDrawn): boolean =>
  views === "today" || views === "both";

export function useTreeCounts(issueKey: string, views: TreeViewsDrawn): TreeCounts | undefined {
  return useQuery({
    ...conversationTreeQuery(issueKey),
    ...EVENT_FRESH,
    enabled: drawsTree(views),
    select: treeCountsOf,
  }).data;
}

/**
 * How many entries a view draws: those of the tree, those of the written document, or both. It is
 * undefined until every read it adds up has answered.
 */
export function entriesDrawn(
  views: TreeViewsDrawn,
  inTree: number | undefined,
  written: number | undefined
): number | undefined {
  const nodes = drawsTree(views) ? inTree : 0;
  const blocks = drawsWritten(views) ? written : 0;
  return views === "wait" || nodes === undefined || blocks === undefined
    ? undefined
    : nodes + blocks;
}
