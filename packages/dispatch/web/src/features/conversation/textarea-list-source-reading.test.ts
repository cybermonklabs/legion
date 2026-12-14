import { expect, spyOn, test } from "bun:test";
import * as markdown from "mdast-util-from-markdown";

import { listNewlineEdit } from "./textarea-list-newline";
import { type Block, boxBlocks, isEmptyItemChain, readerBlocks } from "./textarea-list-source";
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

function press(text: string, key: Key): void {
  if (key === "Enter") listNewlineEdit(text, text.length);
  else listTabEdit(text, text.length, false);
}

/** What a key, or `boxBlocks`, reads of `text`: the whole text, or a line of it. */
function reads(text: string, key: Key | "boxBlocks"): string[] {
  const read = spyOn(markdown, "fromMarkdown");
  try {
    if (key === "boxBlocks") boxBlocks(text);
    else press(text, key);
    return read.mock.calls.map(([value]) => String(value));
  } finally {
    read.mockRestore();
  }
}

/** A line read alone, as a chain's own line is, is no whole-text read. */
function wholeReads(text: string, key: Key | "boxBlocks"): number {
  return reads(text, key).filter((value) => value.length > text.length / 2).length;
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
      expect(chainLines(text)).toEqual([]);
      expect(boxBlocks(text)).toEqual(readerBlocks(text));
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
      expect(chainLines(text)).toEqual(Array.from({ length: units }, (_, index) => index * 2 + 2));
      expect(itemReadings(boxBlocks(text)).slice(-2)).toEqual([
        ["a\n- 1.", null, 1],
        ["a\n+", "a\n- 1.", 2],
      ]);
      return count;
    });
    expect(reads[0]).toBeGreaterThan(0);
    expect(reads).toEqual([reads[0], reads[0], reads[0]]);
  });
}

// The new marker's columns are read in the text with the word the contract types after the key,
// so Enter at the end of a text reads it, the text it writes and that one with the word typed.
test("Enter at the end of an outline reads three texts whole", () => {
  const reading = wholeReads(outline(40), "boxBlocks");
  expect(reading).toBeGreaterThan(0);
  expect(wholeReads(outline(40), "Enter")).toBe(3 * reading);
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

test("a rejected lazy marker preserves quoted paragraph words and an earlier chain", () => {
  const text =
    "\t- [ ]\r\n- -\r\n   - 1.\r\n>* a\r\n\t- 1.\r\n>     + a\r\n>         +\r\n        1. -";
  expect(chainLines(text)).toEqual([3]);
  expect(itemReadings(boxBlocks(text))).toEqual([
    ["-", null, 1],
    ["", "-", 2],
    ["", "", 3],
    ["a\r\n- 1.", null, 1],
    ["a\r\n+\r\n1. -", "a\r\n- 1.", 2],
  ]);
  expect(boxBlocks(text).map((block) => block.type)).toEqual(["code", "list", "blockquote"]);
  expect(boxBlocks(text)[0]).toMatchObject({ type: "code", value: "- [ ]" });
});

for (const units of [1, 2, 3, 4, 5, 6]) {
  test(`a quoted cascade of ${units} units keeps its chains and reads its lazy tail as words`, () => {
    const text = quotedCascade(units);
    expect(chainLines(text)).toEqual(Array.from({ length: units }, (_, index) => index * 2 + 2));
    expect(itemReadings(boxBlocks(text))).toEqual([
      ["a", null, 1],
      ...Array.from({ length: units }, (): ItemReading[] => [
        ["", "a", 2],
        ["", "", 3],
      ]).flat(),
      ["a\n- 1.", null, 1],
      ["a\n+", "a\n- 1.", 2],
    ]);
  });
}

test("a rejected lazy marker in an inner quote creates no chain among the following empty items", () => {
  const text = "> - a\n>   > - b\n>       code\n>       -\n>   +\n>     +\n>   \t-\n>     1.";
  expect(chainLines(text)).toEqual([]);
  expect(boxBlocks(text)).toEqual(readerBlocks(text));
});

// In the next two texts, a blank line before the lazy marker line makes its tab take it out of
// its item, and every held candidate below it then reads as code. No candidate stays held, so the
// raw reading stands, and the lines judged against that blank line keep their raw reading.
test("numbered words below a dropped lazy marker line stay words when no chain remains held", () => {
  const text = " # h\n  b\n   - [ ]\n\t-\n        1. -\n        -\t";
  expect(chainLines(text)).toEqual([]);
  expect(boxBlocks(text)).toEqual(readerBlocks(text));
  expect(boxBlocks(text)[2]).toMatchObject({
    children: [
      {
        children: [
          { type: "paragraph" },
          { children: [{ children: [{ children: [{ type: "text" }], type: "paragraph" }] }] },
          { children: [{ children: [] }], ordered: false, type: "list" },
        ],
      },
    ],
    type: "list",
  });
});

test("bare numbered markers under a dropped lazy marker line stay paragraph words", () => {
  const text = "   - [ ]\n\t- -\n      1)\n   b\n      code\n\t1)";
  expect(chainLines(text)).toEqual([]);
  expect(boxBlocks(text)).toEqual(readerBlocks(text));
  expect(boxBlocks(text)[0]).toMatchObject({
    children: [{ children: [{ type: "paragraph" }] }],
    type: "list",
  });
});
