import { type BriefCounts, briefCountsOf } from "../issue-summary/in-short-counts";
import { isCheck, type TreeNode } from "./issue-tree";
import type { CheckState } from "./page-words";
import { filterSignals, presetView } from "./presets";
import { queryTyped } from "./verification-filter/VerificationFilterBody";

export function briefCounts(
  reads: { namesHeld: boolean; readsHeld: boolean; root: TreeNode },
  query: string
): BriefCounts | undefined {
  const { namesHeld, readsHeld, root } = reads;
  const filtered = queryTyped(query);
  if (!readsHeld || (filtered && !namesHeld)) return undefined;
  const checks = new Map<string, CheckState>();
  const walk = (node: TreeNode): void => {
    const { state } = node;
    if (state !== undefined && isCheck(node) && !checks.has(node.id)) {
      checks.set(node.id, state as CheckState);
    }
    for (const child of node.children) walk(child);
  };
  walk(presetView(root, "verification", query).root);
  return briefCountsOf(
    { count: checks.size, states: checks.values() },
    filterSignals(root, query).plan,
    filtered
  );
}
