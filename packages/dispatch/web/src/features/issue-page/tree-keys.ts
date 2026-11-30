import type { TreeNode } from "./issue-tree";
import { type DrawnRow, placeOf, type TreeRow } from "./tree-fold";

/**
 * What the tree's keyboard asks of the model. Pure, over the tree `issue-tree.ts` builds and the
 * rows `tree-fold.ts` draws, so the keys hold no reading of the model of their own and a unit
 * test answers the same question the page does.
 */

/** What tells two rows apart. A row whose path from the issue passes no node under two parents
 *  is told apart by its node: its key is the node's own id, which a move leaves as it is, so the
 *  row, the rows of its subtree, the editor in one of them and the focus on it are the rows that
 *  stood there and not rows drawn anew, and every rule that finds a row by its key finds it
 *  still (R1, `TreeRows.tsx`). A node under two requirements is two rows, and so is every row
 *  below each of them: those rows (`tree-fold.ts`' `shared`, read off the path alone, so a row
 *  built outside a drawing reads it alike: `rowOfPath`) are told apart by their place, the path
 *  from the root down to the node (`placeOf`), since two rows sharing a key would move together.
 *  The row that pages a node's children is keyed by that node's place, marked as the page's.
 *  What the reader folded and the pages of children they drew are kept by the place and never
 *  by the key, which is no place now (`OpenedBranches`, `IssueTree.tsx`'s `unfold`). */
export function rowKeyOf(row: DrawnRow): string {
  if (row.kind === "page") return `page:${placeOfRow(row)}`;
  return row.shared === true ? placeOfRow(row) : row.node.id;
}

/** Where `row` stands (`placeOf`): its node's place, or for the row that pages a node's
 *  children, that node's. */
export function placeOfRow(row: DrawnRow): string {
  return placeOf(row.trail, row.kind === "page" ? row.of.id : row.node.id);
}

/** The place of the row `key` names among `rows` (`placeOf`), undefined where no row of them is
 *  drawn under that key: what the reader's folds, the pages of children they drew and the rows
 *  `treeRows` draws up to (`placed`) are kept by, while the page holds a row by its key
 *  (`rowKeyOf`), which is the node's own id where no node on its path sits under two parents. */
export function placeOfKey(rows: readonly DrawnRow[], key: string): string | undefined {
  const row = rows.find((each) => rowKeyOf(each) === key);
  return row === undefined ? undefined : placeOfRow(row);
}

/** The row of the node `path` ends at, `path` a chain of nodes from the issue down, as every
 *  drawing that holds it draws it (`treeRows`), and undefined for an empty path: what a key or a
 *  write that takes the reader to a node reads the key (`rowKeyOf`) and the place
 *  (`placeOfRow`) of its row from, whether or not the drawing holds that row yet. */
export function rowOfPath(
  path: readonly TreeNode[]
): ({ readonly kind: "node" } & TreeRow) | undefined {
  const node = path.at(-1);
  if (node === undefined) return undefined;
  const shared = path.some((one) => one.alsoUnder.length > 0);
  return {
    kind: "node",
    level: path.length,
    node,
    ...(shared ? { shared } : {}),
    trail: path.slice(0, -1).map((one) => one.id),
  };
}

/** Every node of `root` in reading order, the root first: the order the rows are drawn in, and
 *  the order a key looking for the next node of a kind walks, whatever is folded. */
export function nodesInOrder(root: TreeNode): TreeNode[] {
  const found: TreeNode[] = [];
  const walk = (node: TreeNode): void => {
    found.push(node);
    for (const child of node.children) walk(child);
  };
  walk(root);
  return found;
}

/**
 * The next open question after `from`, in reading order, for a reader standing on one; from
 * anywhere else - no focus at all, or a node that is no question - the first open question of
 * the tree, because a position among nodes that are not questions says nothing about where in
 * the questions the reader is. Undefined when the reader is on the last one, which the key
 * reports rather than wrapping round to a question they have just read (R6).
 */
export function nextQuestion(root: TreeNode, from: string | undefined): TreeNode | undefined {
  const order = nodesInOrder(root);
  const at = order.findIndex((node) => node.id === from && node.question);
  return order.slice(at + 1).find((node) => node.question);
}

/** A reference with the version it pins taken off, so a decision's link to a block and that
 *  block's own address are read as the same node (`dispatch://KEY/spec#b-r1@v3`). */
function withoutVersion(reference: string): string {
  return reference.replace(/@v\d+/g, "");
}

/**
 * The decision behind the node `id`: the first decision of the tree, in reading order, that
 * names that node among its chips. A decision names every node its `shaped` edge reaches, the
 * decisions read's links (`tree-drafts.ts`'s `addDecisions`), which is the one edge the model
 * holds between a decision and what it shaped. An agent's decision is a node of its own; a
 * person's is the answered ask itself, whose node carries those chips.
 *
 * A check no decision names reaches back through the chain it sits in (R10): the decision
 * behind a requirement it is drawn under, which is the decision that informed what the check
 * proves.
 */
export function decisionBehind(root: TreeNode, id: string): TreeNode | undefined {
  const order = nodesInOrder(root);
  const node = order.find((one) => one.id === id);
  if (node === undefined) return undefined;
  const naming = (target: TreeNode): TreeNode | undefined => {
    const addresses = new Set(
      [target.reference, target.id]
        .filter((one): one is string => one !== undefined)
        .map(withoutVersion)
    );
    return order.find(
      (one) =>
        (one.type === "decision" || (one.type === "ask" && one.state === "answered")) &&
        one.chips.some((chip) => addresses.has(withoutVersion(chip.ref)))
    );
  };
  const own = naming(node);
  if (own !== undefined || node.type !== "check") return own;
  for (const requirement of order) {
    if (requirement.type !== "requirement") continue;
    if (!requirement.children.some((child) => child.id === id)) continue;
    const behind = naming(requirement);
    if (behind !== undefined) return behind;
  }
  return undefined;
}
