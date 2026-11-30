import type { IssueDetails } from "../../api/types";
import type { TreeNode } from "./issue-tree";
import type { OutlineReads } from "./outline-reads";
import { readingOf } from "./tree-read/tree-nodes";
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

/**
 * The summary "In short" draws (`IssueThreeThings`): the tree's (`specSummary` of the tree the
 * page holds, `tree`), and until a tree read In short reads its memo from has answered, the issue
 * read's (`issueSummary`). The issue read answers before the page first draws, and the tree read
 * after, so the sentences are drawn in In short's first drawing and do not push its rows, and
 * what stands under them, down when the tree read answers (R3, decision 628). The server takes
 * both by the one rule that marks the memo in the tree read, so the words do not change when the
 * tree's node takes the field's place.
 *
 * The tree reads In short reads its memo from are the outline read, once its answer is held and
 * the tree built and published from it (`OutlineReads.treeHeld`, `treePending`), and the Spec
 * view's read, whose tree `specSummary` looks in where the outline holds no memo
 * (`TreeNode.views`): on Spec the outline read is sent after the first drawing, or not at all
 * below 1024 px. A tree read's answer is the newer and the authority, so once one has answered
 * the field is drawn no more: where the words differ - the spec edited between the two reads -
 * the tree's are drawn, and where the tree holds no memo - it was taken out meanwhile - In short
 * draws none, as for an issue with no memo. An issue read that carries no memo draws In short as
 * the tree alone does.
 */
export function inShortSummary(
  tree: TreeNode | undefined,
  reads: Pick<OutlineReads, "root" | "treeHeld" | "treePending">,
  issue: IssueDetails
): Pick<TreeNode, "tree"> | undefined {
  if (tree !== undefined) return tree;
  const answered = (reads.treeHeld && !reads.treePending) || reads.root.views?.spec !== undefined;
  return answered ? undefined : issueSummary(issue);
}

/**
 * The issue's summary as the issue read carries it (`IssueDetails.memo`): the memo's id and its
 * words, each member as the tree read's memo node carries it. The server has already found it to
 * be the memo, so it is drawn as it is, with no test of where it stands in the spec
 * (`TreeNode.memo`). Its reading is the one the tree's node is given (`readingOf`, which cuts the
 * callout's reading to its content), so the sentences In short splits out of it are the tree's.
 * Undefined where the issue read carries no memo - a server of the release before, a spec that
 * does not open with a callout, an issue with no spec - or no reading of it.
 */
function issueSummary(issue: IssueDetails): Pick<TreeNode, "tree"> | undefined {
  const reading = issue.memo === undefined ? undefined : readingOf(issue.memo);
  return reading === undefined ? undefined : { tree: reading };
}
