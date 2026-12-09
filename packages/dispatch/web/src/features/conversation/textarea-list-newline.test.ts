import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmStrikethroughFromMarkdown } from "mdast-util-gfm-strikethrough";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { gfmItems, type MarkdownNode, markdownItems } from "../../__tests__/markdown-list-items";
import { listNewlineEdit, textareaListNewline } from "./textarea-list-tab";
import { applyListKey, itemDepth } from "./textarea-list-tab-fixture";

/** The text and caret after the newline key with the caret at `caret`, or undefined where the
 *  key is the browser's own newline. */
function pressNewline(text: string, caret = text.length) {
  const edit = listNewlineEdit(text, caret);
  if (edit === undefined) return undefined;
  return { caret: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
}

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  return pressNewline(text, caret)?.text;
}

/** `text` with `Zed` typed at `caret`, where the newline key left the caret. */
function typeZed(text: string, caret: number): string {
  return `${text.slice(0, caret)}Zed${text.slice(caret)}`;
}

/** The blocks GFM reads in the first list item of `markdown`, in order: each paragraph as its
 *  words, a task's box not among them, and each other block as its type. */
function firstItemBlocks(markdown: string): readonly string[] {
  const firstItem = (node: MarkdownNode): MarkdownNode | undefined => {
    if (node.type === "listItem") return node;
    for (const child of node.children ?? []) {
      const found = firstItem(child);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  const tree = fromMarkdown(markdown, {
    extensions: [gfmTaskListItem()],
    mdastExtensions: [gfmTaskListItemFromMarkdown()],
  });
  return (firstItem(tree)?.children ?? []).map((block) =>
    block.type === "paragraph"
      ? (block.children ?? []).map((child) => child.value ?? "").join("")
      : block.type
  );
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay after the new item, where they were unless the
// number grows wider or they are lazy (below). Where an item's marker follows another's on one
// line, the words are the inner item's, and the new item is the next of the inner item's list.
for (const [before, caret, after] of [
  ["- One", 5, "- One\n- "],
  ["* One", 5, "* One\n* "],
  ["+ One", 5, "+ One\n+ "],
  ["-   One", 7, "-   One\n-   "],
  ["1. One", 6, "1. One\n2. "],
  ["9. Nine", 7, "9. Nine\n10. "],
  ["1) One", 6, "1) One\n2) "],
  ["- [ ] One", 9, "- [ ] One\n- [ ] "],
  ["- [x] Done", 10, "- [x] Done\n- [ ] "],
  ["1. [X] Ship", 11, "1. [X] Ship\n2. [ ] "],
  ["- One\n  - Two", 13, "- One\n  - Two\n  - "],
  ["1. One\n   1. Two", 16, "1. One\n   1. Two\n   2. "],
  ["> - One", 7, "> - One\n> - "],
  ["- One\n- Two", 5, "- One\n- \n- Two"],
  ["- - Bravo", 9, "- - Bravo\n  - "],
  ["1. - Bravo", 10, "1. - Bravo\n   - "],
  ["- 1. Bravo", 10, "- 1. Bravo\n  2. "],
] as const) {
  test(`the newline key continues the list: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(applyNewline(before, caret)).toBe(after);
  });
}

// Inside an item's words the newline key splits the item there, as the editor's Enter does: the
// next item of the same list, with the same indent and kind of marker, takes the rest of the line
// and the item's later lines. A number counts on, a wider one moving the later lines at the
// content column with it, and after a task's words the new item gets an empty box. The lines the
// item reads lazily go on with the moved words and stay. The caret ends at the start of the moved
// words, so the words typed next go before them in the new item. Where markers share a line, the
// words are the innermost item's, and that item splits, inside the items whose markers come
// before its own: the new item's line gets their width in spaces.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Alpha\n- Bravo",
    12,
    "- Alpha\n- Br\n- avo",
    15,
    [
      ["Alpha", null, 1, null],
      ["Br", null, 1, null],
      ["avo", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Br", null, 1, null],
      ["Zedavo", null, 1, null],
    ],
  ],
  [
    "1. One\n2. Bravo",
    12,
    "1. One\n2. Br\n3. avo",
    16,
    [
      ["One", null, 1, null],
      ["Br", null, 1, null],
      ["avo", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Br", null, 1, null],
      ["Zedavo", null, 1, null],
    ],
  ],
  [
    "- [x] Bravo",
    8,
    "- [x] Br\n- [ ] avo",
    15,
    [
      ["Br", null, 1, true],
      ["avo", null, 1, false],
    ],
    [
      ["Br", null, 1, true],
      ["Zedavo", null, 1, false],
    ],
  ],
  [
    "9. Nine",
    5,
    "9. Ni\n10. ne",
    10,
    [
      ["Ni", null, 1, null],
      ["ne", null, 1, null],
    ],
    [
      ["Ni", null, 1, null],
      ["Zedne", null, 1, null],
    ],
  ],
  [
    "- One",
    3,
    "- O\n- ne",
    6,
    [
      ["O", null, 1, null],
      ["ne", null, 1, null],
    ],
    [
      ["O", null, 1, null],
      ["Zedne", null, 1, null],
    ],
  ],
  [
    "9. Nine\n   1. Child",
    5,
    "9. Ni\n10. ne\n    1. Child",
    10,
    [
      ["Ni", null, 1, null],
      ["ne", null, 1, null],
      ["Child", "ne", 2, null],
    ],
    [
      ["Ni", null, 1, null],
      ["Zedne", null, 1, null],
      ["Child", "Zedne", 2, null],
    ],
  ],
  [
    "- One\nlazy",
    3,
    "- O\n- ne\nlazy",
    6,
    [
      ["O", null, 1, null],
      ["ne\nlazy", null, 1, null],
    ],
    [
      ["O", null, 1, null],
      ["Zedne\nlazy", null, 1, null],
    ],
  ],
  [
    "- - Bravo",
    6,
    "- - Br\n  - avo",
    11,
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["avo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["Zedavo", "", 2, null],
    ],
  ],
  [
    "1. - Bravo",
    7,
    "1. - Br\n   - avo",
    13,
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["avo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["Zedavo", "", 2, null],
    ],
  ],
  [
    "- 1. Bravo",
    7,
    "- 1. Br\n  2. avo",
    13,
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["avo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["Br", "", 2, null],
      ["Zedavo", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key splits an item inside its words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// At the start of an item's words, or before them on its line, where the editor has no place and
// reads the caret at the start of the words (the line's start, the indent, a quote prefix, the
// marker, its padding or a task's box), the newline key splits the item at that start: the item
// before the caret is left empty, and the new item takes all the words. A task's box stays with
// its words, and the emptied item gets the empty box, as the editor's Enter leaves them. An item
// with nothing after its marker cannot interrupt a paragraph, so where the emptied item opens its
// list right after one, a blank line goes before it. The caret ends at the start of the words.
for (const [before, at, after, caret, items, typed] of [
  [
    "- [x] Bravo",
    0,
    "- [ ] \n- [x] Bravo",
    13,
    [
      ["[ ]", null, 1, null],
      ["Bravo", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["ZedBravo", null, 1, true],
    ],
  ],
  [
    "- [x] Bravo",
    3,
    "- [ ] \n- [x] Bravo",
    13,
    [
      ["[ ]", null, 1, null],
      ["Bravo", null, 1, true],
    ],
    [
      ["[ ]", null, 1, null],
      ["ZedBravo", null, 1, true],
    ],
  ],
  [
    "- Bravo",
    0,
    "- \n- Bravo",
    5,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "1. Bravo",
    1,
    "1. \n2. Bravo",
    7,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "> - Bravo",
    0,
    "> - \n> - Bravo",
    9,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - Bravo",
    8,
    "- Alpha\n\n  - \n  - Bravo",
    18,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["ZedBravo", "Alpha", 2, null],
    ],
  ],
  [
    "Para\n- Bravo",
    5,
    "Para\n\n- \n- Bravo",
    11,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["ZedBravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo",
    4,
    "- - \n  - Bravo",
    9,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["ZedBravo", "", 2, null],
    ],
  ],
  [
    "- - Bravo",
    3,
    "- - \n  - Bravo",
    9,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["ZedBravo", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key splits an item at the start of its words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// The outer of two markers that share a line opens its item with no words, and the editor gives
// that item one place, before the inner item: a caret at the line's start or right after the
// first marker stands there, and only a caret past it, in the inner marker, stands at the inner
// item's words. So the newline key there splits the outer item, as the editor's Enter does: the
// line keeps an empty item, and the new item takes the inner one.
test("the newline key before an inner marker splits the outer item", () => {
  for (const at of [0, 2]) {
    expect(pressNewline("- - Bravo", at)).toEqual({ caret: 5, text: "- \n- - Bravo" });
  }
  expect(gfmItems("- \n- - Bravo")).toEqual([
    ["", null, 1, null],
    ["", null, 1, null],
    ["Bravo", "", 2, null],
  ]);
});

/** A run of an item's words as GFM reads them: its text, and its marks sorted and joined by `+`
 *  (`delete`, `emphasis`, `inlineCode`, `link <address>`, `strong`), or "" for none. */
type Run = readonly [text: string, marks: string];

/** A node of GFM's tree as far as `itemRuns` reads it, a link's address and a task's box too. */
interface InlineNode extends MarkdownNode {
  readonly url?: string;
  readonly checked?: boolean | null;
  readonly children?: readonly InlineNode[];
}

/** Each list item GFM reads in `markdown`, in document order: its box (checked, unchecked, or
 *  null where it is no task) and the runs of its first paragraph's words. */
function itemRuns(markdown: string): readonly (readonly [boolean | null, readonly Run[]])[] {
  const items: (readonly [boolean | null, readonly Run[]])[] = [];
  const addRuns = (nodes: readonly InlineNode[], marks: readonly string[], runs: Run[]) => {
    for (const node of nodes) {
      const mark = node.type === "link" ? `link ${node.url}` : node.type;
      if (node.type === "text") runs.push([node.value ?? "", [...marks].sort().join("+")]);
      else if (node.type === "inlineCode") {
        runs.push([node.value ?? "", [...marks, mark].sort().join("+")]);
      } else addRuns(node.children ?? [], [...marks, mark], runs);
    }
  };
  const walk = (node: InlineNode) => {
    if (node.type === "listItem") {
      const runs: Run[] = [];
      const first = node.children?.[0];
      if (first?.type === "paragraph") addRuns(first.children ?? [], [], runs);
      items.push([node.checked ?? null, runs]);
    }
    for (const child of node.children ?? []) walk(child);
  };
  walk(
    fromMarkdown(markdown, {
      extensions: [gfmStrikethrough(), gfmTaskListItem()],
      mdastExtensions: [gfmStrikethroughFromMarkdown(), gfmTaskListItemFromMarkdown()],
    })
  );
  return items;
}

// Inside inline markup the newline key splits the item as the editor's Enter does, which leaves
// the words on each side of the caret with the marks they had. Each mark the caret stands in, of
// strong, emphasis, strikethrough, a link and a code span, closes before the new line and opens
// again after the new marker, so GFM reads each item's words with the editor's marks, and a link
// as two links to the same address. Strong, emphasis and strikethrough cannot close after a space
// or open before one, so at a space the marks close before it, and the spaces after the caret go:
// GFM reads no space at the start of an item's words, and the editor's stored Markdown puts the
// space outside the marks. A code span keeps its spaces. The caret ends after the markup opened
// again, so the words typed next take its marks, as in the editor; the editor's code mark does not
// reach the words typed before it, so the caret ends before a code span's backtick. After a split
// at a space the words typed there run on into the next word, where the editor's run keeps the
// space.
for (const [before, at, after, caret, items, typed] of [
  [
    "- **Bold text**",
    8,
    "- **Bold**\n- **text**",
    15,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zedtext", "strong"]]],
    ],
  ],
  [
    "- **Bold text**",
    6,
    "- **Bo**\n- **ld text**",
    13,
    [
      [null, [["Bo", "strong"]]],
      [null, [["ld text", "strong"]]],
    ],
    [
      [null, [["Bo", "strong"]]],
      [null, [["Zedld text", "strong"]]],
    ],
  ],
  [
    "- *em text*",
    5,
    "- *em*\n- *text*",
    10,
    [
      [null, [["em", "emphasis"]]],
      [null, [["text", "emphasis"]]],
    ],
    [
      [null, [["em", "emphasis"]]],
      [null, [["Zedtext", "emphasis"]]],
    ],
  ],
  [
    "- *em text*",
    4,
    "- *e*\n- *m text*",
    9,
    [
      [null, [["e", "emphasis"]]],
      [null, [["m text", "emphasis"]]],
    ],
    [
      [null, [["e", "emphasis"]]],
      [null, [["Zedm text", "emphasis"]]],
    ],
  ],
  [
    "- ~~del text~~",
    7,
    "- ~~del~~\n- ~~text~~",
    14,
    [
      [null, [["del", "delete"]]],
      [null, [["text", "delete"]]],
    ],
    [
      [null, [["del", "delete"]]],
      [null, [["Zedtext", "delete"]]],
    ],
  ],
  [
    "- ~~del text~~",
    5,
    "- ~~d~~\n- ~~el text~~",
    12,
    [
      [null, [["d", "delete"]]],
      [null, [["el text", "delete"]]],
    ],
    [
      [null, [["d", "delete"]]],
      [null, [["Zedel text", "delete"]]],
    ],
  ],
  [
    "- [link text](https://example.com)",
    7,
    "- [link](https://example.com)\n- [text](https://example.com)",
    33,
    [
      [null, [["link", "link https://example.com"]]],
      [null, [["text", "link https://example.com"]]],
    ],
    [
      [null, [["link", "link https://example.com"]]],
      [null, [["Zedtext", "link https://example.com"]]],
    ],
  ],
  [
    "- [link text](https://example.com)",
    5,
    "- [li](https://example.com)\n- [nk text](https://example.com)",
    31,
    [
      [null, [["li", "link https://example.com"]]],
      [null, [["nk text", "link https://example.com"]]],
    ],
    [
      [null, [["li", "link https://example.com"]]],
      [null, [["Zednk text", "link https://example.com"]]],
    ],
  ],
  [
    "- `code text`",
    7,
    "- `code`\n- ` text`",
    11,
    [
      [null, [["code", "inlineCode"]]],
      [null, [[" text", "inlineCode"]]],
    ],
    [
      [null, [["code", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          [" text", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- `code text`",
    5,
    "- `co`\n- `de text`",
    9,
    [
      [null, [["co", "inlineCode"]]],
      [null, [["de text", "inlineCode"]]],
    ],
    [
      [null, [["co", "inlineCode"]]],
      [
        null,
        [
          ["Zed", ""],
          ["de text", "inlineCode"],
        ],
      ],
    ],
  ],
  [
    "- **a *b c* d**",
    8,
    "- **a *b***\n- ***c* d**",
    17,
    [
      [
        null,
        [
          ["a ", "strong"],
          ["b", "emphasis+strong"],
        ],
      ],
      [
        null,
        [
          ["c", "emphasis+strong"],
          [" d", "strong"],
        ],
      ],
    ],
    [
      [
        null,
        [
          ["a ", "strong"],
          ["b", "emphasis+strong"],
        ],
      ],
      [
        null,
        [
          ["Zedc", "emphasis+strong"],
          [" d", "strong"],
        ],
      ],
    ],
  ],
  [
    "- [x] **Bold text**",
    10,
    "- [x] **Bo**\n- [ ] **ld text**",
    21,
    [
      [true, [["Bo", "strong"]]],
      [false, [["ld text", "strong"]]],
    ],
    [
      [true, [["Bo", "strong"]]],
      [false, [["Zedld text", "strong"]]],
    ],
  ],
  [
    "- **Bold** text",
    8,
    "- **Bold**\n-  text",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", ""]]],
    ],
    [
      [null, [["Bold", "strong"]]],
      [null, [["Zed text", ""]]],
    ],
  ],
] as const) {
  test(`the newline key closes and opens again the markup it splits: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
    expect(itemRuns(typeZed(after, caret))).toEqual(typed);
  });
}

// A split inside marks at a space takes the space out, which after the new marker would move the
// new item's content column: the item's child list, which the editor keeps in the item, stays in
// it.
test("the newline key inside marks keeps the item's later lines in the new item", () => {
  const edit = pressNewline("- **Bold text**\n  - Kid", 8);
  expect(edit).toEqual({ caret: 15, text: "- **Bold**\n- **text**\n  - Kid" });
  expect(itemRuns(edit?.text ?? "")).toEqual([
    [null, [["Bold", "strong"]]],
    [null, [["text", "strong"]]],
    [null, [["Kid", ""]]],
  ]);
  expect(itemDepth(edit?.text ?? "", "Kid")).toBe(2);
});

// Between plain words the editor's Enter leaves the blanks after the caret at the start of the new
// item's words and its caret before them, so the words typed there go before the blanks. The box
// keeps the blanks after the new marker and ends the caret before them, where they widen the
// marker's padding and so the new item's content column: the item's later lines at or past that
// column move right as far and stay in the new item, as the editor keeps them, before and after
// typing. GFM reads the blanks as padding, where the editor's words start with them. Padding of
// five columns or more is one column to CommonMark, and the rest code, so there the blanks go and
// nothing moves; the words typed there run on into the next word, where the editor keeps the
// blanks. After a task's new box the blanks are the task's words to GFM, as in the editor, and
// move nothing. A line the item reads lazily goes on with the moved words.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Bold text\n  - Kid",
    6,
    "- Bold\n-  text\n   - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
  [
    "1. Bold text\n   - Kid",
    7,
    "1. Bold\n2.  text\n    - Kid",
    11,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
  [
    "- [ ] Bold text\n      - Kid",
    10,
    "- [ ] Bold\n- [ ]  text\n      - Kid",
    17,
    [
      ["Bold", null, 1, false],
      [" text\n- Kid", null, 1, false],
    ],
    [
      ["Bold", null, 1, false],
      ["Zed text\n- Kid", null, 1, false],
    ],
  ],
  [
    "- [ ] Bold    text\n  - Kid",
    10,
    "- [ ] Bold\n- [ ]     text\n  - Kid",
    17,
    [
      ["Bold", null, 1, false],
      ["    text", null, 1, false],
      ["Kid", "    text", 2, null],
    ],
    [
      ["Bold", null, 1, false],
      ["Zed    text", null, 1, false],
      ["Kid", "Zed    text", 2, null],
    ],
  ],
  [
    "- Bold  text\n  - Kid",
    6,
    "- Bold\n-   text\n    - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed  text", null, 1, null],
      ["Kid", "Zed  text", 2, null],
    ],
  ],
  [
    "- Bold    text\n  - Kid",
    6,
    "- Bold\n- text\n  - Kid",
    9,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zedtext", null, 1, null],
      ["Kid", "Zedtext", 2, null],
    ],
  ],
  [
    "- Bold text\nlazy",
    6,
    "- Bold\n-  text\nlazy",
    9,
    [
      ["Bold", null, 1, null],
      ["text\nlazy", null, 1, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text\nlazy", null, 1, null],
    ],
  ],
  [
    "> - Bold text\n>   - Kid",
    8,
    "> - Bold\n> -  text\n>    - Kid",
    13,
    [
      ["Bold", null, 1, null],
      ["text", null, 1, null],
      ["Kid", "text", 2, null],
    ],
    [
      ["Bold", null, 1, null],
      ["Zed text", null, 1, null],
      ["Kid", "Zed text", 2, null],
    ],
  ],
] as const) {
  test(`the newline key before blanks keeps the item's later lines in the new item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// The editor has no place inside a mark's delimiters, and the edge of marked words is the place
// next to the mark outside it: a caret in an opening delimiter or at the start of the marked words
// stands before the mark, and one in a closing delimiter or at the end of the words after it. So
// the key splits there as between any two words. A mark that goes on past the marker line's end
// closes at the end of the words on that line and opens again where the new item's words start,
// on the next line.
for (const [before, at, after, caret, items] of [
  [
    "- **Bold**",
    3,
    "- \n- **Bold**",
    5,
    [
      [null, []],
      [null, [["Bold", "strong"]]],
    ],
  ],
  [
    "- **Bold**",
    8,
    "- **Bold**\n- ",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, []],
    ],
  ],
  [
    "- **Bold**",
    9,
    "- **Bold**\n- ",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, []],
    ],
  ],
  [
    "- **Bold\n  text**",
    8,
    "- **Bold**\n- \n  **text**",
    13,
    [
      [null, [["Bold", "strong"]]],
      [null, [["text", "strong"]]],
    ],
  ],
] as const) {
  test(`the newline key at the edge of markup splits outside it: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(itemRuns(after)).toEqual(items);
  });
}

// The box does not split a picture, an inline HTML tag, an autolink or a reference link as the
// editor holds them, nor a code span where a backtick or a space at the edge of a part would
// change the code GFM reads, nor one the marker line ends inside. There the newline is the
// browser's own.
for (const [text, at] of [
  ["- ![alt text](https://example.com/a.png)", 7],
  ["- a <b>bold</b> c", 6],
  ["- <https://example.com>", 12],
  ["- [link text][ref]\n\n[ref]: https://example.com", 7],
  ["- ``a`b``", 6],
  ["- `code\n  text`", 7],
] as const) {
  test(`the newline key inside markup the box does not split stays native: ${JSON.stringify(text)} at ${at}`, () => {
    expect(listNewlineEdit(text, at)).toBeUndefined();
  });
}

// A number wider than the item's moves the new item's content column right by the width it gains,
// so the item's later lines at or past its content column move as far and stay in the new item,
// as they do when the editor's Enter splits the item there. A line the item reads lazily, less
// indented, and a blank line stay where they are. The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "9. Nine\n   1. Child",
    "9. Nine\n10. \n    1. Child",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["Child", "", 2, null],
    ],
  ],
  [
    "99. Nn\n    - Child",
    "99. Nn\n100. \n     - Child",
    12,
    [
      ["Nn", null, 1, null],
      ["", null, 1, null],
      ["Child", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   more words\n10. Ten",
    "9. Nine\n10. \n    more words\n10. Ten",
    12,
    [
      ["Nine", null, 1, null],
      ["more words", null, 1, null],
      ["Ten", null, 1, null],
    ],
  ],
  [
    "9. Nine\n   1. A\n\n   2. B",
    "9. Nine\n10. \n    1. A\n\n    2. B",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["A", "", 2, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   more\nlazy",
    "9. Nine\n10. \n    more\nlazy",
    12,
    [
      ["Nine", null, 1, null],
      ["more\nlazy", null, 1, null],
    ],
  ],
  [
    "9. \n   1. B",
    "9. \n10. \n    1. B",
    8,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key keeps a wider number's later lines in its item: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// The lines an item reads lazily right after its marker line, left of its content column or short
// of its quotes, would fall out of the list after the new item's marker line, which holds no
// words. So the newline key moves them to the item's content column, a wider number's shift
// included, inside the item's quotes. Once a line at the content column opens the new item's
// paragraph, the lazy lines after it continue that paragraph and stay. GFM reads the items the
// editor's Enter makes at the same place, though the editor writes the paragraph's line breaks
// as spaces. The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "- One\nlazy",
    "- One\n- \n  lazy",
    8,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "9. Nine\nlazy",
    "9. Nine\n10. \n    lazy",
    12,
    [
      ["Nine", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "- One\nlazy\nmore",
    "- One\n- \n  lazy\n  more",
    8,
    [
      ["One", null, 1, null],
      ["lazy\nmore", null, 1, null],
    ],
  ],
  [
    "- One\nlazy\n  more\nlast",
    "- One\n- \n  lazy\n  more\nlast",
    8,
    [
      ["One", null, 1, null],
      ["lazy\nmore\nlast", null, 1, null],
    ],
  ],
  [
    "> - One\n> lazy",
    "> - One\n> - \n>   lazy",
    12,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "> - One\nlazy",
    "> - One\n> - \n>   lazy",
    12,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    ">- One\nlazy",
    ">- One\n>- \n>   lazy",
    10,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "> > - One\n> lazy",
    "> > - One\n> > - \n> >   lazy",
    16,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key's new item takes the item's lazy lines: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// A marker that ends its line before a blank line starts an empty item, which holds none of what
// follows. So where blank lines follow an item's marker line and the item goes on after them, in a
// later paragraph or a child list, the newline key puts the new item's marker line after the blank
// lines, right before that content, and the new item holds it, as it does after the editor's Enter
// at the same place. A wider number still moves the content right, and a task's new item still
// gets an empty box. An item that ends at the blank line, and one that goes on before it, get the
// new marker line right after their own line. The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "1. One\n\n   More of one\n2. Two",
    "1. One\n\n2. \n   More of one\n2. Two",
    11,
    [
      ["One", null, 1, null],
      ["More of one", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- One\n\n  - Kid\n- Two",
    "- One\n\n- \n  - Kid\n- Two",
    9,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "9. Nine\n\n   More\n10. Ten",
    "9. Nine\n\n10. \n    More\n10. Ten",
    13,
    [
      ["Nine", null, 1, null],
      ["More", null, 1, null],
      ["Ten", null, 1, null],
    ],
  ],
  [
    "> - One\n>\n>   More\n> - Two",
    "> - One\n>\n> - \n>   More\n> - Two",
    14,
    [
      ["One", null, 1, null],
      ["More", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- One\n\n\n  More\n- Two",
    "- One\n\n\n- \n  More\n- Two",
    10,
    [
      ["One", null, 1, null],
      ["More", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- [ ] One\n\n  More\n- [ ] Two",
    "- [ ] One\n\n- [ ] \n  More\n- [ ] Two",
    17,
    [
      ["One", null, 1, false],
      ["More", null, 1, false],
      ["Two", null, 1, false],
    ],
  ],
  [
    "- One\n\nAfter",
    "- One\n- \n\nAfter",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  [
    "- One\n  - Kid\n\n  More\n- Two",
    "- One\n- \n  - Kid\n\n  More\n- Two",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Two", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key puts the new item's marker line after the blank lines its item goes on after: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// On an empty item of the first level, one that holds nothing beyond its marker line, the newline
// key ends the list wherever the caret stands on the line, as the editor's Enter does: the item's
// marker goes, a task's box with it, and a blank line goes between the emptied line and each line
// with words right before and after it, none at the start or the end of the text, so that the
// words typed there are a paragraph of their own outside the list. A quote stays around the line
// and its blank lines. The caret stays on the emptied line. GFM reads the same items after the
// key and after typing `Zed` there: `Zed` is no item.
for (const [before, at, after, caret, items] of [
  ["- ", 2, "", 0, []],
  ["1. ", 3, "", 0, []],
  ["- [x] ", 6, "", 0, []],
  ["- One\n- ", 8, "- One\n\n", 7, [["One", null, 1, null]]],
  ["1. One\n2. ", 10, "1. One\n\n", 8, [["One", null, 1, null]]],
  ["- [ ] One\n- [ ] ", 16, "- [ ] One\n\n", 11, [["One", null, 1, false]]],
  ["> - One\n> - ", 12, "> - One\n>\n> ", 12, [["One", null, 1, null]]],
  ["- Alpha\n- ", 8, "- Alpha\n\n", 9, [["Alpha", null, 1, null]]],
  [
    "- Alpha\n- \n- Bravo",
    10,
    "- Alpha\n\n\n\n- Bravo",
    9,
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  ["- \n- Alpha", 1, "\n\n- Alpha", 0, [["Alpha", null, 1, null]]],
  ["> - Alpha\n> - ", 14, "> - Alpha\n>\n> ", 14, [["Alpha", null, 1, null]]],
  ["- One\n- \nAfter", 8, "- One\n\n\n\nAfter", 7, [["One", null, 1, null]]],
] as const) {
  test(`the newline key on an empty item of the first level ends the list: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(items);
  });
}

// On an empty last item of a sublist, the newline key moves the item out one level, wherever the
// caret stands on the line, as Shift+Tab moves it and as the editor's Enter does: it becomes the
// next item of its parent's list, with the number Shift+Tab gives it. A bare marker gets the
// space after it that typing into the item needs. An empty task stays a task, with an unchecked
// box, as the editor leaves it, and a box with no space after it gets one, so the words typed
// there are the task's. A new empty item that Tab nested under its parent's words is a list item
// too, though CommonMark reads it as more of those words. The caret ends at the end of the moved
// marker line, so the words typed next go into the moved item.
for (const [before, at, after, caret, items, typed] of [
  [
    "- Parent\n  - ",
    13,
    "- Parent\n- ",
    11,
    [
      ["Parent", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- Parent\n  - ",
    9,
    "- Parent\n- ",
    11,
    [
      ["Parent", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "1. Parent\n   1. ",
    16,
    "1. Parent\n1. ",
    13,
    [
      ["Parent", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  - Two\n  - Three\n  - ",
    27,
    "- One\n  - Two\n  - Three\n- ",
    26,
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["Three", "One", 2, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["Three", "One", 2, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  - Two\n  - ",
    18,
    "- One\n  - Two\n- ",
    16,
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Two", "One", 2, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  - ",
    10,
    "- One\n- ",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "1. One\n   1. ",
    13,
    "1. One\n1. ",
    10,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- One\n  -",
    9,
    "- One\n- ",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "> - One\n>   - ",
    14,
    "> - One\n> - ",
    12,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- [x] One\n  - [ ] ",
    18,
    "- [x] One\n- [ ] ",
    16,
    [
      ["One", null, 1, true],
      ["[ ]", null, 1, null],
    ],
    [
      ["One", null, 1, true],
      ["Zed", null, 1, false],
    ],
  ],
  [
    "- [x] One\n  - [x] ",
    18,
    "- [x] One\n- [ ] ",
    16,
    [
      ["One", null, 1, true],
      ["[ ]", null, 1, null],
    ],
    [
      ["One", null, 1, true],
      ["Zed", null, 1, false],
    ],
  ],
  [
    "- [x] One\n  - [X]",
    17,
    "- [x] One\n- [ ] ",
    16,
    [
      ["One", null, 1, true],
      ["[ ]", null, 1, null],
    ],
    [
      ["One", null, 1, true],
      ["Zed", null, 1, false],
    ],
  ],
  [
    "- Parent\n  - Before\n  - [ ]",
    27,
    "- Parent\n  - Before\n- [ ] ",
    26,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["[ ]", null, 1, null],
    ],
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Zed", null, 1, false],
    ],
  ],
] as const) {
  test(`the newline key moves an empty last item of a sublist out: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// On an empty item of a sublist with an item after it, the newline key takes the marker away, a
// task's box with it, and leaves the line in the parent item at the parent's content column, as
// the editor's Enter makes the item a paragraph of the parent. A blank line goes between that line
// and the items right before and after it, which stay in sublists of the parent: without it a
// later number other than 1 could not interrupt the paragraph typed there. The later items keep
// their numbers, and the blank lines keep the quote prefix. The caret ends on the line at the
// parent's content column, where `Zed` typed is a paragraph of the parent between its sublists.
for (const [before, at, after, caret, items] of [
  [
    "- Parent\n  - Before\n  - \n  - Tail",
    24,
    "- Parent\n  - Before\n\n  \n\n  - Tail",
    23,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
  ],
  [
    "1. Parent\n   1. Before\n   2. \n   3. Tail",
    29,
    "1. Parent\n   1. Before\n\n   \n\n   3. Tail",
    27,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
  ],
  [
    "- [ ] Parent\n  - [ ] Before\n  - [ ] \n  - [ ] Tail",
    36,
    "- [ ] Parent\n  - [ ] Before\n\n  \n\n  - [ ] Tail",
    31,
    [
      ["Parent", null, 1, false],
      ["Before", "Parent", 2, false],
      ["Tail", "Parent", 2, false],
    ],
  ],
  [
    "> - Parent\n>   - Before\n>   - \n>   - Tail",
    30,
    "> - Parent\n>   - Before\n>\n>   \n>\n>   - Tail",
    30,
    [
      ["Parent", null, 1, null],
      ["Before", "Parent", 2, null],
      ["Tail", "Parent", 2, null],
    ],
  ],
] as const) {
  test(`the newline key on an empty item inside a sublist with an item after it leaves a paragraph line of the parent: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    const typed = typeZed(after, caret);
    expect(gfmItems(typed)).toEqual(items);
    expect(firstItemBlocks(typed)).toEqual(["Parent", "list", "Zed", "list"]);
  });
}

// An item is empty only when it holds nothing beyond its marker line. On a blank marker line
// whose item holds more, nothing after the marker but maybe a task's box, the newline key splits
// the item as the editor's Enter does: the line keeps an empty item, and the new item of the same
// list takes the box, checked or not, and everything the item held. The caret ends at the end of
// the new item's marker line, after its box.
for (const [before, after, caret, items] of [
  [
    "- [ ]\n  words",
    "- \n- [ ]\n  words",
    8,
    [
      ["", null, 1, null],
      ["words", null, 1, false],
    ],
  ],
  [
    "- [x]\n  words",
    "- \n- [x]\n  words",
    8,
    [
      ["", null, 1, null],
      ["words", null, 1, true],
    ],
  ],
  [
    "- \n  - B",
    "- \n- \n  - B",
    5,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "-\n  - B",
    "-\n- \n  - B",
    4,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "1. \n   1. B",
    "1. \n2. \n   1. B",
    7,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "> - \n>   - B",
    "> - \n> - \n>   - B",
    9,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key on a blank marker line of an item that holds more splits it: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// Away from a list item's own line the newline key is the browser's: in plain text, in code, on
// an item's later line, on a number that cannot start a list inside a paragraph, and on a bare
// marker under a paragraph.
for (const [text, caret] of [
  ["Plain text", 10],
  ["# Heading", 9],
  ["```md\n- One", 11],
  ["    - One", 9],
  ["- One\n  more", 12],
  ["Before\n2. Two", 13],
  ["Before\n- ", 9],
] as const) {
  test(`the newline key stays native: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(listNewlineEdit(text, caret)).toBeUndefined();
  });
}

// CommonMark reads at most nine digits as a list number, so the item after 999999999 gets no
// marker: the newline key adds the browser's plain new line, and the list keeps its one item.
// The largest nine-digit number is still reached by counting on.
test("after item 999999999 the newline key adds a plain line and no marker", () => {
  const text = "999999999. One";
  expect(listNewlineEdit(text, text.length)).toBeUndefined();
  const native = `${text}\n`;
  expect(markdownItems(native).map(([words]) => words)).toEqual(["One"]);
  expect(applyNewline("99999999. Eight")).toBe("99999999. Eight\n100000000. ");
});

// A list written with the newline key and Tab alone: the key continues each list, Tab nests the
// new item, the key continues the sublist, the key on its empty last item moves it out to the
// first level, and the key on it there ends the list. CommonMark reads the second and third items
// under the first.
for (const [first, nested, next, outdented] of [
  ["- One", "- One\n  - Two\n  - Three", "  - ", "- "],
  ["1. One", "1. One\n   1. Two\n   2. Three", "   3. ", "3. "],
  ["- [ ] One", "- [ ] One\n  - [ ] Two\n  - [ ] Three", "  - [ ] ", "- [ ] "],
] as const) {
  test(`the newline key and Tab write a nested list: ${JSON.stringify(first)}`, () => {
    let text = `${applyNewline(first)}Two`;
    text = applyListKey(text, text.length, false) ?? "";
    text = `${applyNewline(text)}Three`;
    expect(text).toBe(nested);
    expect(itemDepth(text, "One")).toBe(1);
    expect(itemDepth(text, "Two")).toBe(2);
    expect(itemDepth(text, "Three")).toBe(2);
    const continued = applyNewline(text);
    expect(continued).toBe(`${nested}\n${next}`);
    const lifted = applyNewline(continued ?? "");
    expect(lifted).toBe(`${nested}\n${outdented}`);
    expect(applyNewline(lifted ?? "")).toBe(`${nested}\n\n`);
  });
}

/** Puts in `document.execCommand`, which happy-dom lacks, a stand-in that does to `field` what the
 *  browser's insertText and delete do: the text, none for delete, takes the selection's place,
 *  and the caret goes after it. Returns the commands it ran and the step that takes it out. */
function standInExecCommand(field: HTMLTextAreaElement) {
  const commands: (readonly [string, string | undefined])[] = [];
  const original = document.execCommand;
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string, _showUi?: boolean, value?: string) => {
      commands.push([command, value]);
      field.setRangeText(value ?? "", field.selectionStart, field.selectionEnd, "end");
      return true;
    },
  });
  const restore = () => {
    Object.defineProperty(document, "execCommand", { configurable: true, value: original });
  };
  return { commands, restore };
}

// The newline key makes its whole edit, the later lines it moves included, with one native
// insertText, so one undo takes it back, and then puts the caret at the end of the new item's
// marker line, which the edit reaches past.
test("the newline key's one insertText leaves the caret after the new item's marker", () => {
  const field = document.createElement("textarea");
  field.value = "9. Nine\n   1. Child";
  field.setSelectionRange(7, 7);
  const { commands, restore } = standInExecCommand(field);
  try {
    const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
    expect(textareaListNewline(event, field, "Enter")).toBe(true);
    expect(event.defaultPrevented).toBe(true);
    expect(commands).toEqual([["insertText", "\n10. \n    "]]);
    expect(field.value).toBe("9. Nine\n10. \n    1. Child");
    expect([field.selectionStart, field.selectionEnd]).toEqual([12, 12]);
  } finally {
    restore();
  }
});

// Each other edit of the key is one native command too, insertText, or delete where the edit only
// takes text away, so one undo takes it back. The caret then goes where the edit puts it, which
// the command does not leave it at: at the start of the words a split moves, at the end of a
// moved marker line, and on the line an empty item leaves.
for (const [value, at, command, after, caret] of [
  ["- Alpha\n- Bravo", 12, ["insertText", "\n- "], "- Alpha\n- Br\n- avo", 15],
  ["- Bravo", 0, ["insertText", "\n- "], "- \n- Bravo", 5],
  ["- Parent\n  - ", 13, ["insertText", "- "], "- Parent\n- ", 11],
  ["- Alpha\n- \n- Bravo", 10, ["insertText", "\n\n\n"], "- Alpha\n\n\n\n- Bravo", 9],
  ["- ", 2, ["delete", undefined], "", 0],
] as const) {
  test(`the newline key's one command leaves the caret where its edit puts it: ${JSON.stringify(value)} at ${at}`, () => {
    const field = document.createElement("textarea");
    field.value = value;
    field.setSelectionRange(at, at);
    const { commands, restore } = standInExecCommand(field);
    try {
      const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
      expect(textareaListNewline(event, field, "Enter")).toBe(true);
      expect(event.defaultPrevented).toBe(true);
      expect(commands).toEqual([command]);
      expect(field.value).toBe(after);
      expect([field.selectionStart, field.selectionEnd]).toEqual([caret, caret]);
    } finally {
      restore();
    }
  });
}

// The newline key leaves a box that takes no typing alone, as it does an input method's Enter,
// an Enter a host's own key took, and an Enter over a selection. Ctrl/Cmd+Enter and Alt+Enter
// stay the host's. Only the box's own newline key continues a list: Shift+Enter keeps its plain
// line where the newline key is Enter, and Enter keeps the host's send where Shift+Enter is.
for (const state of [
  "readOnly",
  "disabled",
  "held",
  "composing",
  "keyCode229",
  "prevented",
  "selection",
  "ctrlKey",
  "metaKey",
  "altKey",
  "Shift+Enter where Enter adds a line",
  "Enter where Enter sends",
] as const) {
  test(`the newline key leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(state === "selection" ? 11 : 17, 17);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      altKey: state === "altKey",
      cancelable: true,
      ctrlKey: state === "ctrlKey",
      isComposing: state === "composing",
      key: "Enter",
      keyCode: state === "keyCode229" ? 229 : 13,
      metaKey: state === "metaKey",
      shiftKey: state === "Shift+Enter where Enter adds a line",
    });
    if (state === "prevented") event.preventDefault();
    const newlineKey = state === "Enter where Enter sends" ? "Shift+Enter" : "Enter";
    expect(textareaListNewline(event, field, newlineKey)).toBe(false);
    expect(event.defaultPrevented).toBe(state === "prevented");
    expect(field.value).toBe("- Before\n- Target");
    expect([field.selectionStart, field.selectionEnd]).toEqual([
      state === "selection" ? 11 : 17,
      17,
    ]);
  });
}
