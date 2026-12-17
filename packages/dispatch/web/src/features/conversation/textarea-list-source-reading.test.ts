import { expect, spyOn, test } from "bun:test";
import * as markdown from "mdast-util-from-markdown";

import {
  boxBlocks,
  isEmptyItemChain,
  micromarkBlocks as readerBlocks,
} from "./textarea-list-box-reading";
import { splitPlan } from "./textarea-list-fixture";
import { listNewlineEdit } from "./textarea-list-newline";
import { checkedNewline } from "./textarea-list-newline-intent";
import type { Block } from "./textarea-list-reading";
import { listTabEdit } from "./textarea-list-tab";

type Key = "Enter" | "Tab";

/** A fresh last item keeps each key from reusing the box's cached readings of an earlier text,
 *  including on a rerun of this file. */
function outline(topics: number): string {
  const pairs = Array.from({ length: topics }, (_, index) => `- Topic ${index}\n  - `);
  return `${pairs.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

/** An item whose words alternate with chain lines: each chain line stands under the item's words
 *  only once the chain line above it is read as a chain, so a reader that settles one chain line
 *  per whole-text read reads this text once per unit. */
function alternating(units: number): string {
  const lines = Array.from({ length: units }, () => "  - - \n  b");
  return `- a\n${lines.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

function quotedCascade(units: number, salt = ""): string {
  const lines = Array.from({ length: units }, () => ">   - -\n>    a");
  return `> - a${salt === "" ? "" : ` ${salt}`}\n${lines.join("\n")}\n>* a\n\t- 1.\n>     + a\n>         +`;
}

function indentedLazyPrefix(units: number): string {
  const lines = Array.from({ length: units }, () => "      - - \n      b");
  return `   - a\n    -\n${lines.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

/** An item that holds chains of empty items, each under a paragraph whose last line stands four
 *  columns past the item's content. Until the chain above that paragraph is read, the line goes
 *  on with the words of that chain's own item, where it is no code. */
function deeperLineChains(units: number): string {
  const lines = Array.from({ length: units }, () => "  - - \n    - -\n  a\n  a\n      -");
  return `- - a\n${lines.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

function press(text: string, key: Key, caret = text.length): void {
  if (key === "Enter") listNewlineEdit(text, caret);
  else listTabEdit(text, caret, false);
}

/** What a key at `caret`, or `boxBlocks`, reads of `text`: the whole text, or a line of it. */
function reads(text: string, key: Key | "boxBlocks", caret = text.length): string[] {
  const read = spyOn(markdown, "fromMarkdown");
  try {
    if (key === "boxBlocks") boxBlocks(text);
    else press(text, key, caret);
    return read.mock.calls.map(([value]) => String(value));
  } finally {
    read.mockRestore();
  }
}

/** A line read alone, as a chain's own line is, is no whole-text read. */
function wholeReads(text: string, key: Key | "boxBlocks", caret = text.length): number {
  return reads(text, key, caret).filter((value) => value.length > text.length / 2).length;
}

/** The physical line numbers the box reads as chains of empty items. */
function chainLines(text: string): number[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  return starts.flatMap((at, line) => (isEmptyItemChain(text, at) ? [line + 1] : []));
}

type ItemReading = [words: string, parent: string | null, depth: number];

function itemReadings(blocks: readonly Block[]): ItemReading[] {
  const items: ItemReading[] = [];
  const visit = (nodes: readonly Block[], parent: string | null, depth: number) => {
    for (const node of nodes) {
      if (node.type === "listItem") {
        const first = node.children[0];
        const words =
          first?.type === "paragraph"
            ? first.children.map((child) => (child.type === "text" ? child.value : "")).join("")
            : "";
        items.push([words, parent, depth + 1]);
        visit(node.children, words, depth + 1);
      } else if (node.type === "list" || node.type === "blockquote") {
        visit(node.children, parent, depth);
      }
    }
  };
  visit(blocks, null, 0);
  return items;
}

for (const key of ["Enter", "Tab"] as const) {
  test(`${key} reads as many whole texts on an 80-topic outline as on a 40-topic one`, () => {
    const reads = wholeReads(outline(40), key);
    expect(reads).toBeGreaterThan(0);
    expect(wholeReads(outline(80), key)).toBe(reads);
  });

  test(`${key} reads as many whole texts on an alternating outline of 10, 20 and 40 units`, () => {
    // Both keys run once first, so that no count holds work a key does only on its first use.
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    const reads = [10, 20, 40].map((units) => wholeReads(alternating(units), key));
    expect(reads[0]).toBeGreaterThan(0);
    expect(reads).toEqual([reads[0], reads[0], reads[0]]);
  });

  // The empty item above the outline is a candidate line under no item's words, which the box
  // reads before the outline's chain lines: settling them at once must not end at it.
  test(`${key} reads as many whole texts on an alternating outline of 10, 20 and 40 units under an empty item`, () => {
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    const reads = [10, 20, 40].map((units) => wholeReads(`-\n\n${alternating(units)}`, key));
    expect(reads[0]).toBeGreaterThan(0);
    expect(reads).toEqual([reads[0], reads[0], reads[0]]);
  });

  test(`${key} reads as many whole texts on an alternating outline of 5, 10, 20 and 40 units after a lazy indent`, () => {
    press(indentedLazyPrefix(2), "Enter");
    press(indentedLazyPrefix(2), "Tab");
    const reads = [5, 10, 20, 40].map((units) => {
      const text = indentedLazyPrefix(units);
      const count = wholeReads(text, key);
      expect(chainLines(text)).toEqual(Array.from({ length: units }, (_, index) => index * 2 + 3));
      expect(itemReadings(boxBlocks(text)).slice(0, -1)).toEqual([
        ["a\n-", null, 1],
        ...Array.from({ length: units }, (): ItemReading[] => [
          ["", "a\n-", 2],
          ["", "", 3],
        ]).flat(),
      ]);
      return count;
    });
    expect(reads[0]).toBeGreaterThan(0);
    expect(reads).toEqual([reads[0], reads[0], reads[0], reads[0]]);
  });

  test(`${key} reads as many whole texts on a quoted cascade of 10, 20 and 40 units with a lazy tail`, () => {
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    const reads = [10, 20, 40].map((units) => {
      const text = quotedCascade(units, crypto.randomUUID());
      expect(text.split("\n").slice(1, -4)).toEqual(
        Array.from({ length: units }, () => [">   - -", ">    a"]).flat()
      );
      expect(text.split("\n").slice(-4)).toEqual([">* a", "\t- 1.", ">     + a", ">         +"]);
      const count = wholeReads(text, key);
      expect(chainLines(text)).toEqual([
        ...Array.from({ length: units }, (_, index) => index * 2 + 2),
        units * 2 + 5,
      ]);
      expect(itemReadings(boxBlocks(text)).slice(-3)).toEqual([
        ["a\n- 1.", null, 1],
        ["a", "a\n- 1.", 2],
        ["", "a", 3],
      ]);
      return count;
    });
    expect(reads[0]).toBeGreaterThan(0);
    expect(reads).toEqual([reads[0], reads[0], reads[0]]);
  });
}

for (const key of ["boxBlocks", "Enter", "Tab"] as const) {
  test(`${key} reads as many whole texts on chains under deeper lines of 10, 20 and 40 units`, () => {
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    const texts = [10, 20, 40].map(deeperLineChains);
    const reads = texts.map((text) => wholeReads(text, key));
    expect(reads[0]).toBeGreaterThan(0);
    expect(reads).toEqual([reads[0], reads[0], reads[0]]);
    for (const [index, units] of [10, 20, 40].entries()) {
      expect(chainLines(texts[index])).toEqual(
        Array.from({ length: units - 1 }, (_, chain) => chain * 5 + 7)
      );
    }
  });
}

// The new marker's columns are read in the text with the word the contract types after the key,
// so Enter at the end of a text reads it, the text it writes and that one with the word typed.
test("Enter at the end of an outline reads three texts whole", () => {
  const reading = wholeReads(outline(40), "boxBlocks");
  expect(reading).toBeGreaterThan(0);
  expect(wholeReads(outline(40), "Enter")).toBe(3 * reading);
});

/** An item whose words go on over `lines` lines that each open with a number's `)`, which reads as
 *  words there, as it cannot interrupt a paragraph. */
function numberedLines(lines: number): string {
  const more = Array.from({ length: lines }, () => "  2) x");
  return `- a b\n${more.join("\n")}\n- Last ${crypto.randomUUID()}`;
}

// A split inside the words moves each of those lines into the new item, where the escape pass
// judges whether it would open block syntax: it judges them in the readings the key makes anyway,
// so their number adds no whole-text read, and nine at most are made.
test("Enter inside an item's words reads as many whole texts over 20 and 40 lines that open with block syntax", () => {
  press(numberedLines(2), "Enter", 3);
  const text = numberedLines(20);
  const edit = listNewlineEdit(text, 3);
  const written =
    edit === undefined ? text : `${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`;
  expect(written).toBe(text.replace("- a b", "- a\n-  b").replaceAll("\n  2) x", "\n   2) x"));
  const reads = [20, 40].map((lines) => wholeReads(numberedLines(lines), "Enter", 3));
  expect(reads[0]).toBeGreaterThan(0);
  expect(reads[0]).toBeLessThanOrEqual(9);
  expect(reads).toEqual([reads[0], reads[0]]);
});

for (const key of ["Enter", "Tab"] as const) {
  test(`${key} reads as many lines alone on an alternating outline of 10, 20 and 40 units`, () => {
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    const lines = [10, 20, 40].map((units) => {
      const text = alternating(units);
      return reads(text, key).filter((value) => value.length <= text.length / 2).length;
    });
    expect(lines).toEqual([lines[0], lines[0], lines[0]]);
  });
}

const letter = (level: number) => String.fromCharCode(97 + (level % 26));

/** A nest of `levels` marks whose openers `a` and `b` alternate with a word after each, and whose
 *  closers stand glued, innermost first, with the caret inside the innermost, and `tail` at the end
 *  of the words: the text and the caret. A fresh paragraph after it keeps the key from reusing the
 *  box's readings of an earlier press. */
function alternatingNest(levels: number, a: string, b: string, tail = ""): [string, number] {
  const open = Array.from({ length: levels }, (_, i) => `${i % 2 === 0 ? a : b}w${i} `).join("");
  const close = Array.from({ length: levels }, (_, i) => (i % 2 === 0 ? a : b))
    .reverse()
    .join("");
  const head = `- a ${open}k`;
  return [`${head} m${close} b${tail}\n\nLast ${crypto.randomUUID()}`, head.length];
}

/** `levels` worded levels alternating `*` and `_` over four emphases glued at the new item's
 *  start, whose split leaves out marks (`alternatingNest` for the rest). */
function droppingNest(levels: number): [string, number] {
  const outer = Array.from({ length: levels }, (_, i) => `${i % 2 === 0 ? "*" : "_"}${letter(i)} `);
  const closers = Array.from(
    { length: levels },
    (_, i) => ` ${letter(i)}${i % 2 === 0 ? "*" : "_"}`
  );
  const head = `- ${outer.join("")}*k _l *m _n x`;
  return [`${head} y_*_*${closers.reverse().join("")}\n\nLast ${crypto.randomUUID()}`, head.length];
}

// A split inside a nest of marks writes many of them with the other emphasis character, and the
// check judges each such respelling put back alone (`changesNeeded`): the pairing arithmetic reads
// each with no read of its own, and GFM reads the text with a mark put back only where the
// arithmetic reads it alike, which refuses the form (one read per refused form, the next row). A
// marker line that holds words is no chain of empty items, which takes no read either
// (`emptyItemChain`). So the key reads three whole texts at 200 levels and at 1,000: the text, the
// form it writes, and that form with a word typed at its caret.
for (const [name, nest] of [
  ["`*` and `__`", (levels: number) => alternatingNest(levels, "*", "__")],
  ["`**` and `_`", (levels: number) => alternatingNest(levels, "**", "_")],
  ["`*` glued", (levels: number) => alternatingNest(levels, "*", "*")],
  ["`**` glued", (levels: number) => alternatingNest(levels, "**", "**")],
  ["`*` and `_` that leaves out marks", droppingNest],
] as const) {
  test(`Enter inside a nest of ${name} reads three whole texts at 200 and at 1,000 levels`, () => {
    const reads = [200, 1000].map((levels) => {
      const [text, caret] = nest(levels);
      return wholeReads(text, "Enter", caret);
    });
    expect(reads).toEqual([3, 3]);
  }, 60_000);
}

// The plan writes the new item's emphasis with the other character where GFM reads it alike with
// the person's own: the arithmetic reads it alike put back, and GFM confirms that with one read of
// the new item's paragraph with it put back (`readsAlikeTogether`), for each form the bytes rule
// refuses, the plain form and the form with a blank line before the new marker line; the contract
// throws on the plan.
test("a split that respells a mark it need not reads that mark put back once for each form", () => {
  const after = `\n\nLast ${crypto.randomUUID()}`;
  const text = `- *x y* z${after}`;
  const plan = splitPlan(0, 2, 5, [{ end: 7, start: 4, text: "* \n- _y_" }], 10);
  const read = spyOn(markdown, "fromMarkdown");
  try {
    expect(() => checkedNewline(text, plan, 5)).toThrow("bytes are not kept");
    const putBack = read.mock.calls.filter(([value]) => String(value).includes("*y* z"));
    const block = "\n\n<!--x-->\n\n*y* z\n\n<!--x-->\n\n";
    expect(putBack.map(([value]) => String(value))).toEqual([block, block]);
  } finally {
    read.mockRestore();
  }
});

// Where the words hold a bracket, an angle bracket, an `@` or a web address, the arithmetic leaves
// the respelled marks to GFM, which reads them all in one document of the paragraph once for each
// mark put back (`readsAlikeTogether`): four whole texts at 20 levels and at 200, the text, the
// form, that one read, and the form with a word typed at its caret.
for (const tail of [" [x]", " [x](u)", " <b>", " a@b.co", " www.x.co"]) {
  test(`Enter inside a nest of marks whose words end in ${JSON.stringify(tail)} reads four whole texts at 20 and at 200 levels`, () => {
    const reads = [20, 200].map((levels) => {
      const [text, caret] = alternatingNest(levels, "*", "__", tail);
      return wholeReads(text, "Enter", caret);
    });
    expect(reads).toEqual([4, 4]);
  });
}

/** An item whose words go on over `rows` pairs of lazy lines, each a header row and a delimiter
 *  row that GFM reads as a table once the split moves them to the new item's content column, the
 *  caret at the end of the item's first line. */
function tableRows(rows: number): [string, number] {
  const pairs = Array.from({ length: rows }, () => "x | y\n-|-");
  const head = "- a | b | c";
  return [`${head}\n${pairs.join("\n")}\n\nLast ${crypto.randomUUID()}`, head.length];
}

// The escape pass puts a backslash before every row that would head a table at once, and one GFM
// read of each row's lines confirms where the rule, which judges them one after another, puts one
// (`batchedOpeningEscapes`).
for (const rows of [3, 300]) {
  test(`Enter over ${rows} pairs of table rows that the split moves reads at most nine whole texts`, () => {
    const [text, caret] = tableRows(rows);
    expect(wholeReads(text, "Enter", caret)).toBeLessThanOrEqual(9);
  }, 60_000);
}

test("Enter inside an item's words over 1,000 lines that open with block syntax reads as many whole texts as over 20", () => {
  const reads = [20, 1000].map((lines) => wholeReads(numberedLines(lines), "Enter", 3));
  expect(reads[0]).toBeLessThanOrEqual(9);
  expect(reads).toEqual([reads[0], reads[0]]);
});

// A body row under the moved rows reads as no paragraph before the escapes, so the escape pass
// puts it among those it escapes at once, but once the row above it takes its backslash it is a
// paragraph's words: the confirm read disagrees, and the rule judges the rows one after another,
// which escapes only the delimiter row.
test("the escape pass judges the rows one after another where its confirm read disagrees", () => {
  const text = "- a | b | c\nx | y\n-|-\n-z|w";
  const edit = listNewlineEdit(text, 11);
  expect(
    edit === undefined
      ? undefined
      : {
          caret: edit.caret,
          text: `${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`,
        }
  ).toEqual({ caret: 14, text: "- a | b | c\n- \n  x | y\n  \\-|-\n  -z|w" });
});

// Probed readings of the text, the form and the typed form, each of a few marker-only lines.
test("Enter after numbered empty items reads at most nine whole texts", () => {
  const text = `- A\n  1.\n\n  2. \n  3. C\n\nLast ${crypto.randomUUID()}`;
  expect(wholeReads(text, "Enter", 22)).toBeLessThanOrEqual(9);
});

for (const [family, inner] of [
  ["nested-marker", "    - -"],
  ["numbered-marker", "    1. 1."],
] as const) {
  test(`boxBlocks and keys batch ${family} candidates inside earlier chains`, () => {
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    for (const key of ["boxBlocks", "Enter", "Tab"] as const) {
      const reads = [3, 6, 12, 24].map((units) => {
        const last = `Last ${crypto.randomUUID()}`;
        const lines = Array.from({ length: units }, () => `  - - \n${inner}\n  b`);
        const text = `- a\n${lines.join("\n")}\n- ${last}`;
        const count = wholeReads(text, key);
        expect(chainLines(text)).toEqual(
          Array.from({ length: units }, (_, index) => index * 3 + 2)
        );
        const blocks = boxBlocks(text);
        expect(itemReadings(blocks)).toEqual([
          ["a", null, 1],
          ...Array.from({ length: units }, (): ItemReading[] => [
            ["", "a", 2],
            ["", "", 3],
            ["", "", 3],
            ["", "", 4],
          ]).flat(),
          [last, null, 1],
        ]);
        const item = blocks[0]?.type === "list" ? blocks[0].children[0] : undefined;
        expect(
          item?.children
            .filter((child) => child.type === "paragraph")
            .map((paragraph) =>
              paragraph.children.map((child) => (child.type === "text" ? child.value : "")).join("")
            )
        ).toEqual(["a", ...Array.from({ length: units }, () => "b")]);
        return count;
      });
      expect(reads[0]).toBeGreaterThan(0);
      expect(reads).toEqual([reads[0], reads[0], reads[0], reads[0]]);
    }
  });
}

for (const [family, inner, ordered] of [
  ["nested-marker", "- -", false],
  ["numbered-marker", "1. 1.", true],
] as const) {
  test(`boxBlocks and keys batch quote-held ${family} candidates inside earlier chains`, () => {
    press(alternating(2), "Enter");
    press(alternating(2), "Tab");
    for (const key of ["boxBlocks", "Enter", "Tab"] as const) {
      const reads = [3, 6, 12, 24].map((units) => {
        const last = `Last ${crypto.randomUUID()}`;
        const lines = Array.from({ length: units }, () => `  - - \n    > ${inner}\n  b`);
        const text = `- a\n${lines.join("\n")}\n- ${last}`;
        expect(text.split("\n").slice(1, -1)).toEqual(
          Array.from({ length: units }, () => ["  - - ", `    > ${inner}`, "  b"]).flat()
        );
        const count = wholeReads(text, key);
        expect(chainLines(text)).toEqual(
          Array.from({ length: units }, (_, index) => index * 3 + 2)
        );
        const blocks = boxBlocks(text);
        expect(itemReadings(blocks)).toEqual([
          ["a", null, 1],
          ...Array.from({ length: units }, (): ItemReading[] => [
            ["", "a", 2],
            ["", "", 3],
            ["", "", 3],
            ["", "", 4],
          ]).flat(),
          [last, null, 1],
        ]);
        const item = blocks[0]?.type === "list" ? blocks[0].children[0] : undefined;
        expect(item?.children).toMatchObject([
          { type: "paragraph", children: [{ type: "text", value: "a" }] },
          ...Array.from({ length: units }, () => [
            {
              type: "list",
              children: [
                {
                  type: "listItem",
                  children: [
                    {
                      type: "list",
                      ordered: false,
                      children: [{ type: "listItem", children: [] }],
                    },
                    {
                      type: "blockquote",
                      children: [
                        {
                          type: "list",
                          ordered,
                          children: [
                            {
                              type: "listItem",
                              children: [
                                {
                                  type: "list",
                                  ordered,
                                  children: [{ type: "listItem", children: [] }],
                                },
                              ],
                            },
                          ],
                        },
                      ],
                    },
                  ],
                },
              ],
            },
            { type: "paragraph", children: [{ type: "text", value: "b" }] },
          ]).flat(),
        ]);
        return count;
      });
      expect(reads[0]).toBeGreaterThan(0);
      expect(reads).toEqual([reads[0], reads[0], reads[0], reads[0]]);
    }
  });
}

test("a marker line under quoted words below a lazy marker line reads as a chain, after an earlier chain", () => {
  const text =
    "\t- [ ]\r\n- -\r\n   - 1.\r\n>* a\r\n\t- 1.\r\n>     + a\r\n>         +\r\n        1. -";
  expect(chainLines(text)).toEqual([3, 7]);
  expect(itemReadings(boxBlocks(text))).toEqual([
    ["-", null, 1],
    ["", "-", 2],
    ["", "", 3],
    ["a\r\n- 1.", null, 1],
    ["a", "a\r\n- 1.", 2],
    ["", "a", 3],
  ]);
  expect(boxBlocks(text).map((block) => block.type)).toEqual([
    "code",
    "list",
    "blockquote",
    "code",
  ]);
  expect(boxBlocks(text)[0]).toMatchObject({ type: "code", value: "- [ ]" });
});

for (const units of [1, 2, 3, 4, 5, 6]) {
  test(`a quoted cascade of ${units} units keeps its chains and reads the marker line under its lazy tail as a chain`, () => {
    const text = quotedCascade(units);
    expect(chainLines(text)).toEqual([
      ...Array.from({ length: units }, (_, index) => index * 2 + 2),
      units * 2 + 5,
    ]);
    expect(itemReadings(boxBlocks(text))).toEqual([
      ["a", null, 1],
      ...Array.from({ length: units }, (): ItemReading[] => [
        ["", "a", 2],
        ["", "", 3],
      ]).flat(),
      ["a\n- 1.", null, 1],
      ["a", "a\n- 1.", 2],
      ["", "a", 3],
    ]);
  });
}

test("a rejected lazy marker in an inner quote creates no chain among the following empty items", () => {
  const text = "> - a\n>   > - b\n>       code\n>       -\n>   +\n>     +\n>   \t-\n>     1.";
  expect(chainLines(text)).toEqual([]);
  expect(boxBlocks(text)).toEqual(readerBlocks(text));
});

// In the next two texts, a blank line before the lazy marker line would take that line out of its
// item, so it is no chain and stays words. The marker line under those words is a chain all the
// same.
test("numbered markers below a lazy marker line read as a chain under the item's words", () => {
  const text = " # h\n  b\n   - [ ]\n\t-\n        1. -\n        -\t";
  expect(chainLines(text)).toEqual([5]);
  expect(itemReadings(boxBlocks(text))).toEqual([
    ["[ ]\n-", null, 1],
    ["", "[ ]\n-", 2],
    ["", "", 3],
    ["", "[ ]\n-", 2],
  ]);
});

test("a bare numbered marker below a lazy marker line reads as a chain under the item's words", () => {
  const text = "   - [ ]\n\t- -\n      1)\n   b\n      code\n\t1)";
  expect(chainLines(text)).toEqual([3]);
  expect(itemReadings(boxBlocks(text))).toEqual([
    ["[ ]\n- -", null, 1],
    ["", "[ ]\n- -", 2],
  ]);
  expect(boxBlocks(text).map((block) => block.type)).toEqual(["list", "paragraph"]);
});

// The words end in a line that a blank line before it would make code or take out of the item,
// and a lone marker line stands under them, which Dispatch's readers read as a heading's
// underline or as words. The box reads that marker line as an empty item of the item, as Tab
// writes it, and the words above it as the item's paragraph.
const loneMarkerRows: [text: string, chains: number[], items: ItemReading[]][] = [
  [
    "  + a\n  b\n\n* a\n      -\n    -",
    [6],
    [
      ["a\nb", null, 1],
      ["a\n-", null, 1],
      ["", "a\n-", 2],
    ],
  ],
  [
    "*\n- [ ]\n- a\n      1)\n b\n   - \n -\t\n      - a",
    [6],
    [
      ["", null, 1],
      ["[ ]", null, 1],
      ["a\n1)\nb", null, 1],
      ["", "a\n1)\nb", 2],
      ["", null, 1],
      ["a", "", 2],
    ],
  ],
  [
    " \n+ a\n      1. -\n  -\n        a\n *\n  - 1.\n a",
    [4],
    [
      ["a\n1. -", null, 1],
      ["", "a\n1. -", 2],
      ["", null, 1],
      ["", null, 1],
      ["", "", 2],
    ],
  ],
  [
    ">   1.\n> a\n  > - a\n    - -\n>   -\n> 1.\n  > - a\n    [ ]\n>   -\n> - -",
    [5, 9],
    [
      ["", null, 1],
      ["a\n- -", null, 1],
      ["", "a\n- -", 2],
      ["", null, 1],
      ["a\n[ ]", null, 1],
      ["", "a\n[ ]", 2],
      ["", null, 1],
      ["", "", 2],
    ],
  ],
  [
    ">   [ ]\n> code\n  - -\n    > - a\n>   a\n> code\n  > - a\n    +\n>   -\n> -",
    [9],
    [
      ["", null, 1],
      ["", "", 2],
      ["a", "", 2],
      ["a\n+", null, 1],
      ["", "a\n+", 2],
      ["", null, 1],
    ],
  ],
];
for (const [text, chains, items] of loneMarkerRows) {
  test(`a lone marker line under words that end in a deeper or lazy line reads as an empty item: ${JSON.stringify(text)}`, () => {
    expect(chainLines(text)).toEqual(chains);
    expect(itemReadings(boxBlocks(text))).toEqual(items);
  });
}

// Each `  - - ` line under the item's words is a chain of empty items, with the `    - -` line
// under it as more of those items, also where those words end in a line that a blank line before
// it would make code.
test("alternating chains under words that end in a deeper line each read as a chain of empty items", () => {
  const end = "end 8ae57144-c018-4a7c-af0e-454ec738a79b";
  const unit = "  - - \n    - -\n  a\n  a\n      -";
  const text = `- - a\n${unit}\n${unit}\n${unit}\n- ${end}`;
  expect(chainLines(text)).toEqual([7, 12]);
  const chain: ItemReading[] = [
    ["", "", 2],
    ["", "", 3],
    ["", "", 3],
    ["", "", 4],
  ];
  expect(itemReadings(boxBlocks(text))).toEqual([
    ["", null, 1],
    ["a", "", 2],
    ...chain,
    ...chain,
    ...chain,
    [end, null, 1],
  ]);
  const blocks = boxBlocks(text);
  const item = blocks[0]?.type === "list" ? blocks[0].children[0] : undefined;
  expect(item?.children.map((child) => child.type)).toEqual([
    "list",
    "paragraph",
    "list",
    "paragraph",
    "list",
    "paragraph",
  ]);
});

// The chain under `a` leaves the next two lines as indented code in the box's reading, where
// Dispatch's readers read words. micromark starts no empty item right after indented code, but
// Dispatch's readers start one at `   1)`, so the box reads that item, and the code after it, as
// they do.
test("an empty item that Dispatch's readers start after lines the box reads as code stays an item", () => {
  const text = "   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. a\n  # h";
  expect(chainLines(text)).toEqual([2]);
  const blocks = boxBlocks(text);
  expect(blocks.map((block) => [block.type, block.position?.start.offset])).toEqual([
    ["list", 3],
    ["code", 18],
    ["code", 24],
    ["list", 39],
    ["code", 42],
    ["list", 51],
    ["heading", 58],
  ]);
  expect(blocks.slice(3)).toEqual(readerBlocks(text).slice(1));
  expect(blocks[3]).toMatchObject({ children: [{ children: [], type: "listItem" }], type: "list" });
});

// A footnote's definition holds its blocks as a quote does, so a line of markers alone under an
// item's words inside it reads as that item's empty item, on the definition's first line or after
// it, as at the top level and in a quote; micromark reads the words above it as a heading.
for (const [text, line] of [
  ["[^1]: - a\n      - ", 2],
  ["[^1]: - Ec1x\n      -\n      - Go2x", 2],
  ["[^1]: Note\n\n    - Ec1x\n      -\n      - Go2x", 4],
  ["> [^1]: - a\n>       - ", 2],
  ["- P\n  [^1]: - a\n        - ", 3],
] as const) {
  test(`a line of markers alone under an item's words in a footnote's definition reads as a chain: ${JSON.stringify(text)}`, () => {
    expect(chainLines(text)).toEqual([line]);
  });
}
