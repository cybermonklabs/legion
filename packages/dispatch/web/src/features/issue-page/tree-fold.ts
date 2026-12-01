import type { TreeNode } from "./issue-tree";

/**
 * How much of the issue's tree is drawn. Pure, over the model `issue-tree.ts` builds, so the
 * rows, the zoom and the unit tests fold the same way.
 *
 * Every node is drawn, unfolded, at every depth and at every width: the page folds no node
 * itself (part T's R11, dispatch://INFRA-6968's design part 5.1). The one thing that leaves a
 * node's children out is the reader's fold: a row the reader folded, by its fold control or the
 * left arrow, draws its node's first line and how many nodes it holds (`TreeRow.folded`), until
 * they unfold it (`OpenedBranches`' `closed`).
 *
 * Every level is drawn. Past `INDENT_LEVELS` levels a row's indent stops growing (`indentOf`), so
 * a node's words keep their width at 390 px.
 */

/** How many levels a row's indent grows through: a row deeper than this stands at the indent of
 *  this level (part T's R11, root R16's six levels). */
const INDENT_LEVELS = 6;

/** What the reader has done to the outline by hand: the rows they folded. */
export interface OpenedBranches {
  /** The nodes whose children the reader folded. */
  readonly closed: ReadonlySet<string>;
}

/** One row of the tree as the fold leaves it: the node, how deep it sits, and what its own
 *  twisty says. */
export interface TreeRow {
  /** `true` when its children are drawn, `false` when it holds children the reader folded, and
   *  undefined for a node that holds none. */
  readonly expanded?: boolean;
  /** How many nodes the row holds while the reader has it folded: every node under it that the
   *  page holds. Undefined for a row that is not folded. */
  readonly folded?: number;
  readonly level: number;
  readonly node: TreeNode;
  /** The ids of the nodes this row sits under, the outermost first and its own parent last;
   *  empty for the root. One node is drawn under two parents (R23), so this is what tells its
   *  rows apart, down to the rows below them (`rowKeyOf`). */
  readonly trail: readonly string[];
}

/** Every row the tree draws, in reading order: a node's own row. */
export type DrawnRow = { readonly kind: "node" } & TreeRow;

/** Nothing folded by hand, which is how the page opens. */
export const NOTHING_OPENED: OpenedBranches = { closed: new Set() };

/**
 * Every row the tree draws over `root`, in reading order. The root is always unfolded, because
 * an issue drawn as one folded row would say nothing at all, and the node a zoom roots the tree
 * at is drawn open by definition; every row below it is unfolded unless the reader folded it.
 *
 * `above` is the path down to `root` itself, outermost first: the ids a reader who zoomed into
 * it left above the tree (`IssueTree.tsx`). It seeds the trails, so every row is keyed by its
 * path from the issue however much of the tree is drawn, and the pin, the open body and the
 * tree's one tab stop a key holds survive a zoom in both directions (`rowKeyOf`).
 */
export function treeRows(
  root: TreeNode,
  opened: OpenedBranches = NOTHING_OPENED,
  above: readonly string[] = []
): DrawnRow[] {
  const rows: DrawnRow[] = [];
  const walk = (node: TreeNode, level: number, trail: readonly string[]): void => {
    const holds = node.children.length > 0;
    const unfolded = level === 1 || !opened.closed.has(node.id);
    rows.push({
      ...(holds ? { expanded: unfolded } : {}),
      ...(holds && !unfolded ? { folded: node.held } : {}),
      kind: "node",
      level,
      node,
      trail,
    });
    if (!holds || !unfolded) return;
    const below = [...trail, node.id];
    for (const child of node.children) walk(child, level + 1, below);
  };
  walk(root, 1, above);
  return rows;
}

/** How many levels a row at `level` is indented, the tree's first row at none: one a level up
 *  to `INDENT_LEVELS`, and no more past it. */
export function indentOf(level: number): number {
  return Math.min(level, INDENT_LEVELS) - 1;
}

/** The nodes above the one the outline is rooted at, outermost first: the breadcrumb a reader
 *  zooms back out through. Empty while the tree is on the issue itself. */
export function zoomBreadcrumb(root: TreeNode, zoom: string | undefined): TreeNode[] {
  return (pathTo(root, zoom ?? root.id) ?? [root]).slice(0, -1);
}

/** The chain from the root down to `id`, the root first; undefined when the tree holds no such
 *  node. */
export function pathTo(root: TreeNode, id: string): TreeNode[] | undefined {
  if (root.id === id) return [root];
  for (const child of root.children) {
    const below = pathTo(child, id);
    if (below !== undefined) return [root, ...below];
  }
  return undefined;
}
