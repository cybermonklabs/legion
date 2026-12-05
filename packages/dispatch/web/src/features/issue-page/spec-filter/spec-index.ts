import type { CheckBlock } from "../../../api/types";
import { isStatement, type TreeNode } from "../issue-tree";
import { nodesInOrder } from "../tree-keys";
import { statementStandings } from "../verification-filter/statement-state";
import { type SpecMark, statementMark } from "./spec-decided-by";

/**
 * The Spec view's index (design part 3.2, the Statements section of the Contents pane and the
 * Outline sheet): one line for each statement the view draws, in the view's order, with its
 * number and its mark. It is read from the reads the view already holds and by the view's own
 * rules - the rows the Spec filter's view keeps (`presetView`), and each statement's mark by
 * `statementMark` over `statementStandings` - so it narrows with the view's filter and says of
 * each statement what its row says. Pure: the slot draws it, and the unit rows read it.
 */

/** Each statement of the issue's spec by its node id, with its number: its place among the
 *  spec's statements in the whole tree's reading order, from 1, so a filter that leaves some out
 *  numbers none of the others again. The Checks index numbers its groups by it too. */
export function statementNumbers(root: TreeNode): ReadonlyMap<string, number> {
  const numbers = new Map<string, number>();
  for (const node of nodesInOrder(root)) {
    if (isStatement(node) && !numbers.has(node.id)) numbers.set(node.id, numbers.size + 1);
  }
  return numbers;
}

/** One line of the Statements index. */
export interface SpecIndexLine {
  /** How it stands, as its row's mark says (`statementMark`). */
  readonly mark: SpecMark;
  /** The statement, whose first line the line draws. */
  readonly node: TreeNode;
  /** Its number (`statementNumbers`); undefined for a statement the whole tree does not hold. */
  readonly number: number | undefined;
}

/** The Statements index: each statement of `view`, the tree as the Spec filter leaves it, once,
 *  in its order, read against `root`, the whole tree, and `checks`, the issue's results read. */
export function specIndex({
  checks,
  root,
  view,
}: {
  readonly checks: readonly CheckBlock[];
  readonly root: TreeNode;
  readonly view: TreeNode;
}): readonly SpecIndexLine[] {
  const standings = statementStandings(root, checks);
  const numbers = statementNumbers(root);
  const seen = new Set<string>();
  return nodesInOrder(view)
    .slice(1)
    .filter((node) => {
      // A statement the view draws under two parents is one line, at its first place.
      if (!isStatement(node) || seen.has(node.id)) return false;
      seen.add(node.id);
      return true;
    })
    .map((node) => ({
      mark: statementMark(node, standings.get(node.id)),
      node,
      number: numbers.get(node.id),
    }));
}
