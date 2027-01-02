/** The words of one node of the issue page's outline. Its own module so that a reader of the
 *  plan chart alone does not load the outline's own reading of an issue's tree. */
import { wordsOf } from "../refs/tree-fragment";
import type { TreeNode } from "./issue-tree";

export function nodeWords(node: TreeNode): string {
  if (node.type === "issue") {
    const title = node.text;
    return `${node.id} ${title}`;
  }
  return node.tree === undefined ? node.text : wordsOf(node.tree);
}
