/**
 * The newline key in a list that a footnote's definition holds, or in an item that holds a
 * definition: the new marker at the end of an item's words on the definition's first line, which
 * stands where the item's later siblings stay its siblings, the definition an item holds, a list
 * on a definition's first line, and a split before a definition's task's words below its box.
 */

import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { type MarkdownNode, paragraphWords } from "../../__tests__/markdown-list-items";
import { pressedNewline, pressNewline, typeZed } from "./textarea-list-fixture";

/** A node of the tree GFM with footnotes reads, with a list item's box. */
interface TaskNode extends MarkdownNode {
  readonly checked?: boolean | null;
  readonly children?: readonly TaskNode[];
}

/** The blocks of `markdown` as GFM with footnotes reads them: a list item as its box, checked,
 *  unchecked or none, and its blocks; a footnote's definition, a quote or a list as its blocks; a
 *  paragraph as its words. A later item read inside the new item reads otherwise than its
 *  sibling. */
function blocks(markdown: string): readonly unknown[] {
  const show = (node: TaskNode): unknown[] =>
    (node.children ?? []).map((block) => {
      if (block.type === "paragraph") return paragraphWords(block);
      if (block.type === "listItem") return { [`item ${block.checked ?? "-"}`]: show(block) };
      return { [block.type]: show(block) };
    });
  return show(
    fromMarkdown(markdown, {
      extensions: [gfmFootnote(), gfmTaskListItem()],
      mdastExtensions: [gfmFootnoteFromMarkdown(), gfmTaskListItemFromMarkdown()],
    })
  );
}

// On a definition's first line the label takes more columns than the four the definition takes on
// each later line, so an item there can stand right of where a new marker of its list goes, and
// its next item can stand right of that too, short of its content column. At the end of its
// words, lazy lines included, the editor's Enter puts a new empty item between the two, a task
// after a task: the key writes that new marker at the item's own column, so the next item stays a
// sibling and does not read as the new item's. Where a marker at the definition's four columns
// with one space after it already reaches the item's content column, as after `- `, the new
// marker stands there. GFM reads the item and the next before the key, with each item's box
// (`item true`, `item false` or `item -`), and the new item between them after the key (`added`)
// and once `Zed` is typed (`typed`). `|` marks the caret, before the key and after it.
for (const [before, after, [item, next], added, typed] of [
  [
    "[^1]: -   [ ]\n      <b>x</b> y|\n      - [\t] c",
    "[^1]: -   [ ]\n      <b>x</b> y\n      - [ ] |\n      - [\t] c",
    [{ "item false": ["<b>x</b> y"] }, { "item -": ["[\t] c"] }],
    { "item -": ["[ ]"] },
    { "item false": ["Zed"] },
  ],
  [
    "[^1]: -   [ ]\n      a b|\n      - [\t] c",
    "[^1]: -   [ ]\n      a b\n      - [ ] |\n      - [\t] c",
    [{ "item false": ["a b"] }, { "item -": ["[\t] c"] }],
    { "item -": ["[ ]"] },
    { "item false": ["Zed"] },
  ],
  [
    "[^1]: -   a|\n      - c",
    "[^1]: -   a\n      - |\n      - c",
    [{ "item -": ["a"] }, { "item -": ["c"] }],
    { "item -": [] },
    { "item -": ["Zed"] },
  ],
  [
    "[^1]: -   a\n    b y|\n      - c",
    "[^1]: -   a\n    b y\n      - |\n      - c",
    [{ "item -": ["a\nb y"] }, { "item -": ["c"] }],
    { "item -": [] },
    { "item -": ["Zed"] },
  ],
  [
    "[^1]: 1.   a|\n      2. c",
    "[^1]: 1.   a\n      2. |\n      2. c",
    [{ "item -": ["a"] }, { "item -": ["c"] }],
    { "item -": [] },
    { "item -": ["Zed"] },
  ],
  [
    "[^1]: - a|\n    - c",
    "[^1]: - a\n    - |\n    - c",
    [{ "item -": ["a"] }, { "item -": ["c"] }],
    { "item -": [] },
    { "item -": ["Zed"] },
  ],
] as const) {
  test(`the newline key at the end of an item's words on a definition's first line keeps its next item a sibling: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    const defined = (list: readonly unknown[]) => [{ footnoteDefinition: [{ list }] }];
    expect(blocks(before.replace("|", ""))).toEqual(defined([item, next]));
    expect(blocks(text)).toEqual(defined([item, added, next]));
    expect(blocks(typeZed(text, caret))).toEqual(defined([item, typed, next]));
  });
}

// The item's own later blocks go with the new item, at its content column, and the next item stays
// a sibling, in a quote too.
for (const [before, after, read] of [
  [
    "[^1]: -   a|\n        - k\n      - c",
    "[^1]: -   a\n      - |\n        - k\n      - c",
    [
      {
        footnoteDefinition: [
          {
            list: [
              { "item -": ["a"] },
              { "item -": [{ list: [{ "item -": ["k"] }] }] },
              { "item -": ["c"] },
            ],
          },
        ],
      },
    ],
  ],
  [
    "> [^1]: -   a|\n>       - c",
    "> [^1]: -   a\n>       - |\n>       - c",
    [
      {
        blockquote: [
          {
            footnoteDefinition: [
              { list: [{ "item -": ["a"] }, { "item -": [] }, { "item -": ["c"] }] },
            ],
          },
        ],
      },
    ],
  ],
] as const) {
  test(`the newline key at the end of an item's words on a definition's first line moves its later blocks with the new item: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(blocks(text)).toEqual(read);
  });
}

// A footnote's definition that an item holds on a later line stands at that item's content column,
// and so does it in the item a split moves it into, where it stays a definition.
for (const [text, caret, written] of [
  [
    "- P[^m]\n  - [ ] X\n    [^m]: note\n",
    17,
    { caret: 26, text: "- P[^m]\n  - [ ] X\n  - [ ] \n    [^m]: note\n" },
  ],
  [
    "- P[^m]\n  - X\n    [^m]: note\n",
    13,
    { caret: 18, text: "- P[^m]\n  - X\n  - \n    [^m]: note\n" },
  ],
  [
    "* P\n\n  *\n    [^a]: note\n* Q[^a]\n",
    5,
    { caret: 13, text: "* P\n\n  *\n  * \n    [^a]: note\n* Q[^a]\n" },
  ],
] as const) {
  test(`the newline key keeps a footnote's definition an item holds: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A list on the first line of a footnote's definition that an item holds stands in the definition,
// past its label: a new line of that list takes the item's content column and the definition's four
// columns, as the editor's Enter writes it. An empty item removed there, or in a list on a later
// line of such a definition, leaves its line in the definition, past those columns.
for (const [text, caret, written] of [
  ["- x\n\n  [^1]: - a\n", 16, { caret: 25, text: "- x\n\n  [^1]: - a\n      - \n" }],
  ["- x\n\n  [^1]: - a\n", 15, { caret: 24, text: "- x\n\n  [^1]: - \n      - a\n" }],
  ["- x\n  [^1]: - a", 15, { caret: 24, text: "- x\n  [^1]: - a\n      - " }],
  ["1. x\n   [^1]: - a", 16, { caret: 27, text: "1. x\n\n   [^1]: - \n       - a" }],
  [
    "- x\n  [^1]: - a\n        - b",
    15,
    { caret: 24, text: "- x\n  [^1]: - a\n      - \n        - b" },
  ],
  [
    "- P\n  - X\n    [^m]: - a\n",
    23,
    { caret: 34, text: "- P\n  - X\n    [^m]: - a\n        - \n" },
  ],
  ["- P\n  [^1]: - a\n      - ", 24, { caret: 23, text: "- P\n  [^1]: - a\n\n      " }],
  [
    "- x\n  [^1]: y\n      - a\n      - ",
    32,
    { caret: 31, text: "- x\n  [^1]: y\n      - a\n\n      " },
  ],
  ["- [^1]: x\n      - a\n      - ", 27, { caret: 27, text: "- [^1]: x\n      - a\n\n      " }],
  [
    "- [^1]: x\n      - a\n      - \n      - b",
    27,
    { caret: 27, text: "- [^1]: x\n      - a\n\n      \n\n      - b" },
  ],
] as const) {
  test(`the newline key keeps a list on a footnote's first line in the definition an item holds: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(pressedNewline(text, caret)).toEqual(written);
  });
}

// A task on a footnote definition's first line whose words open on the next line, split before
// those words, keeps its box on a new marker line that takes the definition's four columns in
// place of its label, and its words move only as far as a number that gains a digit moves them:
// GFM reads the result as it reads the editor's Enter there, `[^9]: 99.` over `100. [ ] a`. A
// `[\t]` box that the move makes words keeps its bytes, so the key changes nothing there.
for (const [text, carets, written] of [
  [
    "[^9]: 99. [ ]\n        a",
    [0, 6, 13, 22],
    { caret: 37, text: "[^9]: 99. [ ] \n    100. [ ]\n         a" },
  ],
  ["[^9]: 9. [ ]\n       a", [0, 20], { caret: 34, text: "[^9]: 9. [ ] \n    10. [ ]\n        a" }],
  [
    "[^9]: 99) [ ]\n        a",
    [0, 22],
    { caret: 37, text: "[^9]: 99) [ ] \n    100) [ ]\n         a" },
  ],
  [
    "[^9]: 99. [x]\n        a b",
    [0, 22],
    { caret: 37, text: "[^9]: 99. [ ] \n    100. [x]\n         a b" },
  ],
  [
    "[^9]:  9. [ ]\n        a",
    [0, 22],
    { caret: 36, text: "[^9]:  9. [ ] \n    10. [ ]\n         a" },
  ],
  [
    "[^9]: 99. [ ]\n        a\n        b",
    [0, 22],
    { caret: 37, text: "[^9]: 99. [ ] \n    100. [ ]\n         a\n         b" },
  ],
  [
    "> [^9]: 99. [ ]\n>         a",
    [0, 26],
    { caret: 43, text: "> [^9]: 99. [ ] \n>     100. [ ]\n>          a" },
  ],
  [
    "- [^9]: 99. [ ]\n          a",
    [2, 26],
    { caret: 43, text: "- [^9]: 99. [ ] \n      100. [ ]\n           a" },
  ],
  ["[^9]: 99. [\t]\n        a", [0, 22], undefined],
  ["[^9]: 99) [\t]\n        a", [0, 22], undefined],
  ["[^9]: 1. [ ]\n       a", [0], { caret: 32, text: "[^9]: 1. [ ] \n    2. [ ]\n       a" }],
  ["[^9]: 10. [ ]\n        a", [0], { caret: 35, text: "[^9]: 10. [ ] \n    11. [ ]\n        a" }],
  ["[^9]: - [ ]\n      a", [0], { caret: 29, text: "[^9]: - [ ] \n    - [ ]\n      a" }],
  ["[^9]: 99. [ ] a", [6], { caret: 28, text: "[^9]: 99. [ ] \n    100. [ ] a" }],
  ["[^9]: 99. a\n        b", [6], { caret: 20, text: "[^9]: 99. \n    100. a\n         b" }],
] as const) {
  for (const caret of carets) {
    test(`the newline key splits before a definition's task's words below its box: ${JSON.stringify(text)} at ${caret}`, () => {
      expect(pressedNewline(text, caret)).toEqual(written ?? { caret, text });
    });
  }
}
