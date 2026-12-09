import { expect, test } from "bun:test";

import { firstLoadRecord } from "../../__tests__/first-load-fixtures";
import type { DisplayTree } from "../../api/types";
import { nameOf } from "../issue-page/projection-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { blockWordsOf, checkTextOf, firstWordedBlock, wordsOf } from "./tree-fragment";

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

/** A block's words beside the server's reading of them, as one record of the real server's
 *  answers holds both (`first-load-fixtures.ts`). */
interface WordsBesideTree {
  readonly block_id: string;
  readonly text: string;
  readonly text_tree: DisplayTree;
}

/** The checks of the whole results read's record, and the requirements of the coverage's. */
interface ResultsRecord {
  readonly checks: readonly WordsBesideTree[];
}
interface CoverageRecord {
  readonly requirements: readonly WordsBesideTree[];
}

// A check's and a requirement's text are the server's `blockWords` of the block, and the reading
// sent beside them is the same block's tree: read back from the tree, the words are the text the
// server wrote, byte for byte. The records hold a link (its text kept, its target dropped), a
// bare `dispatch://` address (kept as written) and an autolinked URL (dropped, the period after
// it a word of its own), each as the real handler answered it.
test("a block's words read from its reading are the text the server writes for it", () => {
  const { checks } = firstLoadRecord<ResultsRecord>("results").body;
  const { requirements } = firstLoadRecord<CoverageRecord>("coverage").body;
  const pairs = [...checks, ...requirements];
  expect(pairs.length).toBeGreaterThan(0);
  for (const pair of pairs) {
    expect(blockWordsOf(pair.text_tree), pair.block_id).toBe(pair.text);
  }
});

// The server splits each text run where Go's `strings.Fields` does and joins every word with one
// blank, so two runs side by side are two words, where `wordsOf` joins them. It drops each word
// that writes a URL with a scheme outside each `dispatch://` address in it, one that runs on from
// an address into a URL among them, and keeps the bare scheme and a `www.` host, which write no
// URL (`api/results.go`'s `blockWords` and `holdsURL`).
test("a block's words keep the server's own split and drop each word that writes a URL", () => {
  const link = (text: string, href: string): DisplayTree => ({
    marks: [{ attrs: { href }, type: "link" }],
    text,
    type: "text",
  });
  const headline = holding("paragraph", [
    run("Blocked on "),
    run("dispatch://CORE-2/ask/a1", ["strong"]),
    run(", see "),
    run("dispatch://CORE-3", ["inlineCode"]),
  ]);
  const reading = holding("doc", [
    headline,
    holding("paragraph", [
      run("Read "),
      link("the design", "https://example.com/d"),
      run(" first."),
    ]),
    holding("paragraph", [
      run("See https://a.example/x and dispatch://CORE-1,https://a.example/y or (dispatch://)"),
      run(" at www.example.com now"),
    ]),
    holding("paragraph", [run("one\u0085two\ufeffthree\u00a0four")]),
  ]);

  expect(blockWordsOf(reading)).toBe(
    "Blocked on dispatch://CORE-2/ask/a1 , see dispatch://CORE-3 Read the design first." +
      " See and or (dispatch://) at www.example.com now one two\ufeffthree four"
  );
  expect(wordsOf(headline)).toBe("Blocked on dispatch://CORE-2/ask/a1, see dispatch://CORE-3");
  expect(blockWordsOf(holding("doc", []))).toBe("");
});

test("a check keeps its text, otherwise reads its tree, and leaves missing words undefined", () => {
  const tree = holding("doc", [holding("paragraph", [run("tree's words")])]);
  expect(checkTextOf({ text: "written words" })).toBe("written words");
  expect(checkTextOf({ text: "written words", text_tree: tree })).toBe("written words");
  expect(checkTextOf({ text: "", text_tree: tree })).toBe("");
  expect(checkTextOf({ text_tree: tree })).toBe("tree's words");
  expect(checkTextOf({ text_tree: holding("doc", []) })).toBe("");
  expect(checkTextOf({})).toBeUndefined();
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
      reading: { tree },
      ref: "dispatch://CORE-1/artifact/plan-md#b-t1",
    })
  ).toBe("Keep the old page");
});
