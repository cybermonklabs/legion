import { useQuery } from "@tanstack/react-query";
import { withDescendantChecks } from "../conversation-tree/analyses/descendant-checks";
import { assembleTree } from "../conversation-tree/assemble";
import type { ConversationNode } from "../conversation-tree/conversation-wire";
import type { TreeViewsDrawn } from "../conversation-tree/tree-here";
import {
  type ConversationPages,
  conversationTreeQuery,
} from "../conversation-tree/useConversationTree";
import { specGroups, verificationEntries } from "../conversation-tree/views/tree-views";
import { EVENT_FRESH } from "../refs/reference-queries";

export type { TreeViewsDrawn };

export interface TreeCounts {
  readonly spec: number;
  readonly verification: number;
}

export function treeCounts(nodes: readonly ConversationNode[]): TreeCounts {
  const tree = assembleTree(withDescendantChecks(nodes));
  const checks = new Set(
    verificationEntries(tree)
      .flatMap((entry) => entry.checks)
      .map((id) => tree.rows.get(id)?.address ?? id)
  );
  return {
    spec: specGroups(tree).reduce((sum, group) => sum + group.requirements.length, 0),
    verification: checks.size,
  };
}

export function treeCountsOf(read: ConversationPages): TreeCounts {
  return treeCounts(read.pages.flatMap((page) => page.nodes));
}

const drawsTree = (views: TreeViewsDrawn): boolean => views === "tree" || views === "both";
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
