import type { TreeNode } from "./issue-tree";
import type { TreeAnswer } from "./tree-read/tree-read";

/** The issue's summary: its memo, the first block of its spec where that block is a `callout`,
 *  which is the nearest thing today's block schema holds to a summary node, which it does not
 *  hold yet. A callout the read places after another block of the spec - a paragraph, which the
 *  read leaves out - is no memo (`TreeNode.memo`, `docs`' `treeWalk.memoFirst`). The outline
 *  draws no row of it (`slots/body.tsx`), and the Spec view draws it as the issue's three
 *  sentences. It is found in the outline's tree, and where that tree holds none - a Spec view
 *  loaded cold below 1024 px sends no outline read - in the tree the Spec view's own answer
 *  builds (`TreeViews.trees`), which holds the memo. That tree is the Spec view's whole build,
 *  and the outline's tree is made anew at each read's answer, so the summary is found in it once
 *  for each answer of the Spec view's read (`summaries`), and not built again with every read. */
export function specSummary(root: TreeNode, specSlug: string): TreeNode | undefined {
  if (specSlug === "") return undefined;
  const memo = summaryIn(root, specSlug);
  if (memo !== undefined) return memo;
  const answer = root.views?.spec;
  const held = answer === undefined ? undefined : summaries.get(answer);
  if (held !== undefined && held.slug === specSlug) return held.node;
  const spec = root.views?.trees?.spec;
  if (spec === undefined) return undefined;
  const node = summaryIn(spec, specSlug);
  if (answer !== undefined) summaries.set(answer, { node, slug: specSlug });
  return node;
}

/** The summary `tree` itself holds (`specSummary`), with no look into another view's tree: the
 *  memo the outline leaves out, since it prunes only a node its own tree holds (`presets.ts`'
 *  `conversationView`), so its render builds no Spec view's tree to find one. */
export function summaryIn(tree: TreeNode, specSlug: string): TreeNode | undefined {
  if (specSlug === "") return undefined;
  const prefix = `${specSlug}#b-`;
  const walk = (node: TreeNode): TreeNode | undefined => {
    if (node.type === "callout" && node.id.startsWith(prefix) && node.memo !== false) return node;
    for (const child of node.children) {
      const found = walk(child);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  return walk(tree);
}

/** The summary found in the tree each answer of the Spec view's read builds, with the spec's
 *  slug it was found under. */
const summaries = new WeakMap<
  TreeAnswer,
  { readonly node: TreeNode | undefined; readonly slug: string }
>();
