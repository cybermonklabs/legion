import type { TreeNode } from "../issue-tree";

/** The path from `node` down to the own row of the first node under it, in the walk's order, that
 *  `match` holds for: its placement that is no transclusion (part T's second rows). Undefined
 *  where the tree under `node` holds none. */
export function ownPathWhere(
  node: TreeNode,
  match: (node: TreeNode) => boolean
): TreeNode[] | undefined {
  if (match(node)) return [node];
  for (const child of node.children) {
    if (child.transcluded) continue;
    const below = ownPathWhere(child, match);
    if (below !== undefined) return [node, ...below];
  }
  return undefined;
}

/** The path from `node` down to the own row of the node `id`, its placement that is no
 *  transclusion (part T's second rows), or undefined where the tree under `node` holds none. */
export function ownPathTo(node: TreeNode, id: string): TreeNode[] | undefined {
  return ownPathWhere(node, (each) => each.id === id);
}
