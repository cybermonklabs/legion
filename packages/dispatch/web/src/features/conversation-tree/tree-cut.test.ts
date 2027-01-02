import { expect, test } from "bun:test";

import { assembleTree } from "./assemble";
import { enterCut, joinWords, mayGoUp, placeAbove, waitsForItsHalf, withoutRows } from "./tree-cut";
import { READER, treeNode } from "./tree-fixtures";
import type { DrawnItem, Line } from "./tree-lines";

const WORDS = "Ship it today.";

test("Enter at the end of the words opens a row below and keeps the words as they are", () => {
  expect(enterCut(WORDS, WORDS.length, WORDS.length)).toEqual({ at: "end", text: WORDS });
  expect(enterCut(`${WORDS}  `, WORDS.length, WORDS.length)).toEqual({
    at: "end",
    text: `${WORDS}  `,
  });
});

test("Enter in the words cuts them at the caret, and the space at the cut goes", () => {
  expect(enterCut(WORDS, 7, 7)).toEqual({
    at: "words",
    first: "Ship it",
    joint: " ",
    second: "today.",
  });
  expect(enterCut(WORDS, 2, 2)).toEqual({
    at: "words",
    first: "Sh",
    joint: "",
    second: "ip it today.",
  });
});

test("Enter at the start of words opens an empty row above and keeps the words", () => {
  expect(enterCut(WORDS, 0, 0)).toEqual({ at: "start", text: WORDS });
});

test("selected words go before Enter cuts, as in any editor", () => {
  expect(enterCut(WORDS, 4, 7)).toEqual({
    at: "words",
    first: "Ship",
    joint: " ",
    second: "today.",
  });
  expect(enterCut(WORDS, 8, WORDS.length)).toEqual({ at: "end", text: "Ship it " });
  expect(enterCut(WORDS, 0, 8)).toEqual({ at: "start", text: "today." });
});

test("two rows join with one space between their words, and the caret stands where the lower words begin", () => {
  expect(joinWords("The first row.", "Ship it today.")).toEqual({
    caret: 15,
    text: "The first row. Ship it today.",
  });
  expect(joinWords("The first row.  ", "  Ship it.")).toEqual({
    caret: 15,
    text: "The first row. Ship it.",
  });
  expect(joinWords("", "Ship it.")).toEqual({ caret: 0, text: "Ship it." });
});

test("a row opened right above another stands after the row above it at its own level, or first under its parent", () => {
  const items: DrawnItem[] = [
    { depth: 0, id: "a", parent: null },
    { depth: 1, id: "a1", parent: "a" },
    { depth: 0, id: "b", parent: null },
    { depth: 1, id: "b1", parent: "b" },
  ];
  expect(placeAbove(items, "b")).toBe("a");
  expect(placeAbove(items, "a")).toBeNull();
  expect(placeAbove(items, "b1")).toBeNull();
  expect(placeAbove(items, "missing")).toBeNull();
});

const line = (key: string, partial: Partial<Line> = {}): Line => ({
  after: null,
  key,
  kind: "post",
  parent: null,
  text: "",
  ...partial,
});

test("a saved line's words wait while a line cut from it is not stored, and only then", () => {
  const first = line("line:first", { stored: { id: "c-1", kind: "comment" }, text: "Ship it" });
  const second = line("line:second", { takenFrom: "line:first", text: "today." });
  expect(waitsForItsHalf(first, [first, second])).toBe(true);
  const stored = { ...second, stored: { id: "c-2", kind: "comment" as const } };
  expect(waitsForItsHalf(first, [first, stored])).toBe(false);
  expect(waitsForItsHalf(first, [first])).toBe(false);
  const unsent = { ...first, stored: undefined };
  expect(
    waitsForItsHalf(unsent, [unsent, second]),
    "a line never sent has no words to hold back"
  ).toBe(false);
});

test("a row gives its words up only when it is the reader's own to remove, a post or a plain requirement, and nothing stands under or answers it", () => {
  const post = treeNode({ author: [READER], id: "c-post", kind: "comment", text: "Mine." });
  const reply = treeNode({
    id: "c-beside",
    kind: "comment",
    responds_to: "dispatch://CORE-1/comment/c-post",
    text: "An answer beside it.",
  });
  const rule = treeNode({
    author: [READER],
    id: "r-1",
    kind: "requirement",
    state: "proposed",
    text: "A rule.",
  });
  const settled = { ...rule, id: "r-2", state: "settled" as const };
  const fielded = { ...rule, attributes: { owner: "ops" }, id: "r-3" };
  const question = treeNode({ author: [READER], id: "a-1", kind: "ask", text: "Which?" });
  const alone = assembleTree([post, rule, settled, fielded, question]);
  const row = (tree: typeof alone, id: string) => {
    const found = tree.rows.get(id);
    if (found === undefined) throw new Error(`no row ${id}`);
    return found;
  };
  expect(mayGoUp(alone, row(alone, "comment/c-post"), true)).toBe(true);
  expect(mayGoUp(alone, row(alone, "comment/c-post"), false)).toBe(false);
  expect(mayGoUp(alone, row(alone, "requirement/r-1"), true)).toBe(true);
  expect(mayGoUp(alone, row(alone, "requirement/r-2"), true)).toBe(false);
  expect(mayGoUp(alone, row(alone, "requirement/r-3"), true)).toBe(false);
  expect(mayGoUp(alone, row(alone, "ask/a-1"), true)).toBe(false);
  const answered = assembleTree([post, reply]);
  expect(mayGoUp(answered, row(answered, "comment/c-post"), true)).toBe(false);
  const child = treeNode(
    { author: [READER], id: "c-under", kind: "comment", text: "Under it." },
    post
  );
  const over = assembleTree([post, child]);
  expect(mayGoUp(over, row(over, "comment/c-post"), true)).toBe(false);
});

test("a tree without a row draws its parent without it and keeps every other row", () => {
  const post = treeNode({ author: [READER], id: "c-post", kind: "comment", text: "Mine." });
  const child = treeNode(
    { author: [READER], id: "c-under", kind: "comment", text: "Under." },
    post
  );
  const other = treeNode({ author: [READER], id: "c-other", kind: "comment", text: "Other." });
  const tree = assembleTree([post, child, other]);
  const less = withoutRows(tree, new Set(["comment/c-under", "comment/c-other"]));
  expect([...less.rows.keys()]).toEqual(["comment/c-post"]);
  expect(less.rows.get("comment/c-post")?.children).toEqual([]);
  expect(less.roots).toEqual(["comment/c-post"]);
  expect(less.order).toEqual(["comment/c-post"]);
  expect(withoutRows(tree, new Set(["comment/none"]))).toBe(tree);
});
