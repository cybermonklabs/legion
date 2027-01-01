import type { AssembledTree, TreeRow } from "./assemble";
import type { AnsweredWords } from "./kept-lines";
import { revisionOf } from "./tree-lines";

/** The tree with each row that this browser saw answered at a later revision than the read shows. */
function answeredRow(row: TreeRow, { negative, revision, text }: AnsweredWords): TreeRow {
  const { node } = row;
  const at =
    node.kind === "comment" || node.kind === "ask" ? { words_revision: revision } : { revision };
  const attributes =
    node.kind === "check" && negative !== undefined
      ? { ...node.attributes, negative_control: negative }
      : node.attributes;
  return {
    ...row,
    node: { ...node, ...at, attributes, text, text_tree: undefined },
    text,
    tree: undefined,
  };
}

export function withAnswered(
  tree: AssembledTree,
  answered: ReadonlyMap<string, AnsweredWords>
): AssembledTree {
  let rows: Map<string, TreeRow> | undefined;
  for (const [id, words] of answered) {
    const row = tree.rows.get(id);
    const now = row === undefined ? undefined : revisionOf(row);
    if (row === undefined || now === undefined || Number(words.revision) <= Number(now)) continue;
    rows ??= new Map(tree.rows);
    rows.set(id, answeredRow(row, words));
  }
  return rows === undefined ? tree : { ...tree, rows };
}
