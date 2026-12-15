import { expect, test } from "bun:test";
import { READING_MATH_TEXT_TREE, READING_MATH_TREE } from "../../__tests__/reading-math";
import type { DisplayTree } from "../../api/types";
import { nameOf } from "../issue-page/projection-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";
import { firstWordedBlock, treeHead, wordsOf } from "./tree-fragment";

/** One run of text, with the marks it is drawn in. */
function run(text: string, marks: readonly string[] = []): DisplayTree {
  return marks.length === 0
    ? { text, type: "text" }
    : { marks: marks.map((type) => ({ type })), text, type: "text" };
}

/** A node holding `content`. */
function holding(type: string, content: readonly DisplayTree[]): DisplayTree {
  return { content: [...content], type };
}

// The words of the server's reading of a stored text: what an author typed to format them - the
// `**` of a strong run, a list's bullets - is a mark or a node of the tree and no character of
// its words. Two runs that are neighbours in one parent are one stretch of words; anything else
// between two runs - a paragraph's end, a list item's, a hard break - is the one space the
// server writes there (`pmdoc.buildFlattenedText`).
test("the words of a reading hold no formatting symbol, and one space where two runs are apart", () => {
  const reading = holding("doc", [
    holding("paragraph", [run("Keep "), run("the tree", ["strong"]), run(" pure.")]),
    holding("bullet_list", [
      holding("list_item", [holding("paragraph", [run("one")])]),
      holding("list_item", [holding("paragraph", [run("two", ["em"])])]),
    ]),
    holding("paragraph", [run("a line"), { type: "hard_break" }, run("its next")]),
  ]);

  expect(wordsOf(reading)).toBe("Keep the tree pure. one two a line its next");
  expect(wordsOf(run("alone"))).toBe("alone");
  expect(wordsOf(holding("doc", []))).toBe("");
});

test("a bulleted list reads its first item alone", () => {
  const first = holding("list_item", [holding("paragraph", [run("Keep the old page")])]);
  const second = holding("list_item", [holding("paragraph", [run("Then drop it")])]);
  const reading = holding("doc", [holding("bullet_list", [first, second])]);

  expect(firstWordedBlock(reading)).toEqual(holding("doc", [holding("bullet_list", [first])]));
});

test("an item with a nested list reads its own first paragraph", () => {
  const first = holding("paragraph", [run("Outer words")]);
  const inner = holding("bullet_list", [
    holding("list_item", [holding("paragraph", [run("Inner words")])]),
  ]);
  const item = holding("list_item", [first, inner]);
  const reading = holding("doc", [holding("bullet_list", [item])]);
  const kept = holding("doc", [holding("bullet_list", [holding("list_item", [first])])]);

  expect(firstWordedBlock(reading)).toEqual(kept);
});

test("a block quote of two paragraphs reads the first", () => {
  const first = holding("paragraph", [run("First paragraph")]);
  const second = holding("paragraph", [run("Second paragraph")]);
  const reading = holding("doc", [holding("blockquote", [first, second])]);

  expect(firstWordedBlock(reading)).toEqual(holding("doc", [holding("blockquote", [first])]));
});

test("an ordered list keeps the number of the first item with words", () => {
  const empty = holding("list_item", [holding("paragraph", [])]);
  const item = holding("list_item", [holding("paragraph", [run("Keep this step")])]);
  const list = { ...holding("ordered_list", [empty, item]), attrs: { order: 4 } };
  const kept = { ...holding("ordered_list", [item]), attrs: { order: 5 } };

  expect(firstWordedBlock(holding("doc", [list]))).toEqual(holding("doc", [kept]));
});

test("a reading with no words has no first worded block", () => {
  const reading = holding("doc", [
    { type: "horizontal_rule" },
    holding("blockquote", [holding("paragraph", [run(" ")])]),
  ]);

  expect(firstWordedBlock(reading)).toBeUndefined();
});

test("a chip naming a block that opens with a list reads the first item alone", async () => {
  await warmMarkdownRenderer();
  const tree = holding("doc", [
    holding("bullet_list", [
      holding("list_item", [holding("paragraph", [run("Keep the old page")])]),
      holding("list_item", [holding("paragraph", [run("Then drop it")])]),
    ]),
  ]);

  expect(
    nameOf({
      answered: true,
      gone: false,
      reading: { taskComments: WHOLE_TEXT, tree },
      ref: "dispatch://CORE-1/artifact/plan-md#b-t1",
    })
  ).toBe("Keep the old page");
});

// The head's budget counts a formula as its source's characters. In the stored math reading the
// paragraph's lead text takes characters 1 to 8, its inline formula 9 to 11 and its last text
// 12 to 18; the display formula takes 19 to 29, the equation 30 to 62 and the fence 63 to 70.
const MATH_PARAGRAPH = READING_MATH_TREE.content[0];
const [MATH_LEAD, MATH_INLINE, MATH_TRAIL] = MATH_PARAGRAPH.content;
const [, MATH_DISPLAY, MATH_EQUATION, MATH_FENCE] = READING_MATH_TREE.content;

const MATH_PARAGRAPH_CLOSED = {
  ...MATH_PARAGRAPH,
  content: [MATH_LEAD, MATH_INLINE, { ...MATH_TRAIL, text: " first.…" }],
};

test("search-ask-status: a head ending inside an inline formula drops the whole formula", () => {
  const ordinaryParagraph = READING_MATH_TEXT_TREE.content[0];

  expect(treeHead(READING_MATH_TREE, 10)).toEqual({
    ...READING_MATH_TREE,
    content: [{ ...MATH_PARAGRAPH, content: [{ ...MATH_LEAD, text: "Compare …" }] }],
  });
  expect(treeHead(READING_MATH_TEXT_TREE, 10)).toEqual({
    ...READING_MATH_TEXT_TREE,
    content: [
      { ...ordinaryParagraph, content: [{ ...ordinaryParagraph.content[0], text: "Compare…" }] },
    ],
  });
});

test("search-ask-status: a head ending inside a display formula drops the whole formula", () => {
  expect(treeHead(READING_MATH_TREE, 28)).toEqual({
    ...READING_MATH_TREE,
    content: [MATH_PARAGRAPH_CLOSED],
  });
});

test("search-ask-status: a head ending inside an equation formula drops the whole formula", () => {
  expect(treeHead(READING_MATH_TREE, 61)).toEqual({
    ...READING_MATH_TREE,
    content: [MATH_PARAGRAPH_CLOSED, MATH_DISPLAY],
  });
});

test("search-ask-status: a head ending inside a fenced formula drops the whole formula", () => {
  expect(treeHead(READING_MATH_TREE, 69)).toEqual({
    ...READING_MATH_TREE,
    content: [MATH_PARAGRAPH_CLOSED, MATH_DISPLAY, MATH_EQUATION],
  });
});

test("search-ask-status: a formula the head ends on takes no ellipsis", () => {
  expect(treeHead(READING_MATH_TREE, 29)).toEqual({
    ...READING_MATH_TREE,
    content: [MATH_PARAGRAPH_CLOSED, MATH_DISPLAY],
  });

  expect(treeHead(READING_MATH_TREE, 62)).toEqual({
    ...READING_MATH_TREE,
    content: [MATH_PARAGRAPH_CLOSED, MATH_DISPLAY, MATH_EQUATION],
  });
  const inlineOnly = { ...MATH_PARAGRAPH, content: [MATH_INLINE] };
  const inlineBeforeMore = {
    ...READING_MATH_TREE,
    content: [{ ...MATH_PARAGRAPH, content: [MATH_INLINE, MATH_TRAIL] }],
  };
  expect(treeHead(inlineBeforeMore, 3)).toEqual({
    ...READING_MATH_TREE,
    content: [inlineOnly],
  });
  for (const [formula, neighbour, length] of [
    [MATH_DISPLAY, MATH_EQUATION, 11],
    [MATH_EQUATION, MATH_FENCE, 33],
  ] as const) {
    expect(treeHead({ ...READING_MATH_TREE, content: [formula, neighbour] }, length)).toEqual({
      ...READING_MATH_TREE,
      content: [formula],
    });
  }
});

test("search-ask-status: a formula that fits stays whole when the next formula does not fit", () => {
  expect(treeHead(READING_MATH_TREE, 61)).toEqual({
    ...READING_MATH_TREE,
    content: [MATH_PARAGRAPH_CLOSED, MATH_DISPLAY],
  });
  expect(treeHead(READING_MATH_TREE, 69)).toEqual({
    ...READING_MATH_TREE,
    content: [MATH_PARAGRAPH_CLOSED, MATH_DISPLAY, MATH_EQUATION],
  });
  expect(treeHead(READING_MATH_TREE, 70)).toBe(READING_MATH_TREE);
});
