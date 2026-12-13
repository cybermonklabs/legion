import type { TreeNode } from "./issue-tree";
import { type DrawnRow, type OpenedBranches, treeRows } from "./tree-fold";
import { nodesInOrder, rowKeyOf } from "./tree-keys";

/** The outline omits the issue's own row; its header already draws that node. */
export function drawnOutlineRows(
  root: TreeNode,
  opened: OpenedBranches,
  above: readonly string[],
  levels: number,
  issueId: string
): readonly DrawnRow[] {
  const drawn = treeRows(root, opened, above, levels);
  return drawn[0]?.kind === "node" && drawn[0].node.id === issueId
    ? drawn.slice(1).map((row) => ({ ...row, level: row.level - 1 }))
    : drawn;
}

/** The body the initial address or opening focus will draw, before its animation frame. */
export function openingScopeKey(
  root: TreeNode,
  rows: readonly DrawnRow[],
  reveal: readonly TreeNode[] | undefined,
  rootRow: boolean,
  failed = false
): string | undefined {
  const target = reveal?.at(-1);
  const waiting =
    target === undefined && rootRow
      ? nodesInOrder(root).find((node) => node.type === "ask" && node.waiting)
      : undefined;
  if (target === undefined && waiting === undefined && failed) return undefined;
  const id = target?.id ?? waiting?.id;
  const row =
    id === undefined || id === root.id
      ? rootRow
        ? rows.find((one) => one.kind === "node")
        : undefined
      : rows.find((one) => one.kind === "node" && one.node.id === id);
  return row === undefined ? undefined : rowKeyOf(row);
}
/** The widths the tree is read one node at a time at, one level below the node it is on: below
 *  1024 px, where three levels of indent and a row's own words do not fit together. It is
 *  the exact negation of the width the Contents pane is drawn from (`contents-frame.tsx`'s
 *  `CONTENTS_PANE_QUERY`), so no width - a zoomed browser, a fractional device-pixel ratio -
 *  draws the pane beside a tree read one node at a time, or neither. */
export const ZOOMED_TREE_QUERY = "not all and (min-width: 64rem)";
