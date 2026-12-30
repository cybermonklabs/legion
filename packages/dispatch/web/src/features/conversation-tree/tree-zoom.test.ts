import { expect, test } from "bun:test";

import { answerRowId, assembleTree, rowIdOf } from "./assemble";
import { answered, IDS, READER, treeNode } from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";
import { crumbTrail } from "./tree-zoom";

test("a crumb names an answer by the options it chose where the answer wrote no note", () => {
  const post = treeNode({
    author: [READER],
    id: IDS.post,
    kind: "comment",
    text: "A log in order.",
  });
  const ask = answered(treeNode({ id: IDS.q1, kind: "ask", text: "Which order?" }, post), {
    selected: ["Write order"],
    text: "",
  });
  /** A row written after the answer stands under it, where the architect asks the next question. */
  const next = treeNode(
    { id: IDS.q2, kind: "ask", made_at: "2026-12-20T11:05:00Z", text: "How many writers?" },
    ask
  );
  const tree = assembleTree([post, ask, next]);
  const answer = answerRowId(rowIdOf("ask", IDS.q1));
  const under = rowIdOf("ask", IDS.q2);
  expect(tree.rows.get(under)?.parent, "the next question stands under the answer").toBe(answer);
  const crumbs = crumbTrail(tree, under);
  const words = crumbs.map((crumb) => crumb.words);
  expect(words.at(0)).toBe(TREE_WORDS.wholeTree);
  expect(words, "the crumb of an answer reads the option it chose, as the map reads it").toContain(
    "Write order"
  );
  expect(words, "no crumb reads as the word answer alone").not.toContain(TREE_WORDS.kinds.answer);
});
