import { expect, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { storedReading } from "../decision-card/stored-reading";
import { issueDetails } from "../issue-page/issue-read-fixtures";
import { knownTo } from "../issue-page/projection-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { firstWordedBlock, linkedWordsOf, sameDisplayTree, wordsOf } from "./tree-fragment";

function run(text: string, marks: readonly string[] = []): DisplayTree {
  return marks.length === 0
    ? { text, type: "text" }
    : { marks: marks.map((type) => ({ type })), text, type: "text" };
}

function holding(type: string, content: readonly DisplayTree[]): DisplayTree {
  return { content: [...content], type };
}

test("tree equality compares attribute shapes and values without depending on key order", () => {
  const tree: DisplayTree = {
    type: "doc",
    content: [{ type: "paragraph", attrs: { align: "left", flags: [true, null] } }],
  };
  const reordered: DisplayTree = {
    content: [{ attrs: { flags: [true, null], align: "left" }, type: "paragraph" }],
    type: "doc",
  };
  expect(sameDisplayTree(tree, reordered)).toBe(true);
  expect(
    sameDisplayTree(tree, {
      type: "doc",
      content: [{ type: "paragraph", attrs: { align: "left", flags: [true, false] } }],
    })
  ).toBe(false);
  expect(
    sameDisplayTree(tree, {
      type: "doc",
      content: [{ type: "paragraph", attrs: { align: "left", flags: { 0: true, 1: null } } }],
    })
  ).toBe(false);
  expect(
    sameDisplayTree(tree, {
      type: "doc",
      content: [{ type: "paragraph", attrs: { align: "left", other: [true, null] } }],
    })
  ).toBe(false);
  expect(sameDisplayTree(undefined, { type: "doc", content: [] })).toBe(false);
  expect(sameDisplayTree({ type: "doc", content: [] }, { type: "doc" })).toBe(false);
});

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

  const ref = "dispatch://CORE-1/artifact/plan-md#b-t1";
  const { lines } = knownTo({
    issue: issueDetails(),
    targets: [{ gone: false, kind: "block", name: "", ref, text_tree: tree }],
  });
  expect(lines.get(ref)).toBe("Keep the old page");
});

test("a block's words hold no more than 500 characters of the address of each link without words", () => {
  const address = `https://example.com/${"x".repeat(60_000)}`;
  const reading = storedReading(`${"[ ][long] ".repeat(500)}end\n\n[long]: ${address}`);
  const words = linkedWordsOf(reading);
  expect(words.startsWith(`${address.slice(0, 500)} `) && words.endsWith("end")).toBe(true);
  expect(words.length).toBeLessThan(500 * 510);
});
