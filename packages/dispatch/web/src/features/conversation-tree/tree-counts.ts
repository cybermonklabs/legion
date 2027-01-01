import { assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import type { ConversationPages } from "./useConversationTree";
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
