/**
 * Shift+Tab's lift, at a caret and over a selection: the refusal of a selection's moves past
 * maxLength, the later siblings a lifted item adopts, the inner item of a line of two markers and
 * of three, what follows the lifted item in its parent, an empty lifted item and an empty lifted
 * task.
 */

import { expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { EditorState, listTabTransaction, TextSelection } from "@legion/proof-editor/testing";
import { fromMarkdown } from "mdast-util-from-markdown";

import {
  blockWords,
  firstItem,
  type GfmItem,
  gfmItems,
  gfmTree,
  itemWords,
  type MarkdownItems,
  markdownItems,
  paragraphWords,
} from "../../__tests__/markdown-list-items";
import { applyEdit, typeZed } from "./textarea-list-fixture";
import { textareaListKey } from "./textarea-list-keys";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";
import { listTypingEdit } from "./textarea-list-typing";

// Native insertText can cut a replacement at maxLength, so the moves of a selection that would
// pass it are refused whole: the key is taken and the text stays, though moving the first item
// alone would fit.
test("a selection's moves past maxLength are refused whole", () => {
  const text = "- One\n- Two\n- Three";
  const [from, to] = [text.indexOf("Two"), text.length];
  const edit = listSelectionTabEdit(text, from, to, false);
  expect(edit === undefined ? 0 : edit.replacement.length - (edit.end - edit.start)).toBe(4);
  const field = document.createElement("textarea");
  field.value = text;
  field.maxLength = text.length + 2;
  field.setSelectionRange(from, to);
  const event = new KeyboardEvent("keydown", { cancelable: true, key: "Tab", keyCode: 9 });
  expect(textareaListKey(event, field)).toBe(true);
  expect(event.defaultPrevented).toBe(true);
  expect(field.value).toBe(text);
  expect([field.selectionStart, field.selectionEnd]).toEqual([from, to]);
});

// Shift+Tab adopts the lifted item's later siblings. A first adopted item with nothing after its
// marker, or with a marker after its own that cannot interrupt a paragraph, an empty item's or one
// numbered other than 1, with words after it or none, needs a blank line after a paragraph, or
// CommonMark loses it or its sublist: it reads that marker as the item's words. A task's box is
// words to CommonMark, as is a marker that can interrupt a paragraph, and an existing blank or a
// sublist already keeps the item separate. Both paths keep the same words selected and map
// offsets after the blank.
for (const [before, after, items] of [
  [
    "- Parent\n  - First\n  - \n  - Tail",
    "- Parent\n- First\n\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "1. Parent\n   1. First\n   2. \n   3. Tail",
    "1. Parent\n1. First\n\n   1. \n   2. Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - [ ] \n  - Tail",
    "- Parent\n- First\n  - [ ] \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["[ ]", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "> - Parent\n>   - First\n>   - \n>   - Tail",
    "> - Parent\n> - First\n>\n>   - \n>   - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n    - Own\n  - \n  - Tail",
    "- Parent\n- First\n  - Own\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["Own", "First"],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  -\n  - Tail",
    "- Parent\n- First\n\n  -\n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n\n  - \n  - Tail",
    "- Parent\n- First\n\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - - \n  - Tail",
    "- Parent\n- First\n\n  - - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["", ""],
      ["Tail", "First"],
    ],
  ],
  [
    "> - Parent\n>   - First\n>   - - \n>   - Tail",
    "> - Parent\n> - First\n>\n>   - - \n>   - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["", ""],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - - [ ] \n  - Tail",
    "- Parent\n- First\n  - - [ ] \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["[ ]", ""],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - 2. x\n  - Tail",
    "- Parent\n- First\n\n  - 2. x\n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["x", ""],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - 1. x\n  - Tail",
    "- Parent\n- First\n  - 1. x\n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["x", ""],
      ["Tail", "First"],
    ],
  ],
] satisfies readonly (readonly [string, string, MarkdownItems])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps an adopted empty item: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("First");
      const to = from + "First".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from + 3, true)
          : listSelectionTabEdit(before, from, to, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual(items);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe("First");
      expect(edit.map(from + 3)).toBe(moved.indexOf("First") + 3);
      expect(edit.map(before.indexOf("Tail"))).toBe(moved.indexOf("Tail"));
    });
  }
}

// Shift+Tab on the inner item of a line of two markers, Bravo in `  - - Bravo`, lifts Bravo beside
// the outer item, whose line keeps its marker alone. Such an item cannot interrupt a paragraph:
// right after Alpha's words CommonMark would read the bare `-` as a setext underline, and Alpha's
// words would leave the list. So where the outer item opens its list right after a paragraph, a
// blank line, inside the line's quotes, goes before its line, as the editor writes it; an item
// before the outer one already keeps them apart. A caret at the start of Bravo's words and a
// selection of them lift Bravo alike, and keep the same place and words.
for (const [before, after, items] of [
  [
    "- Alpha\n  - - Bravo\n  - Charlie\n- Delta",
    "- Alpha\n\n  -\n  - Bravo\n  - Charlie\n- Delta",
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n   1. 1. Bravo\n   2. Charlie",
    "1. Alpha\n\n   1.\n   1. Bravo\n   2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
      ["Charlie", "Alpha", 2, null],
    ],
  ],
  [
    "- [ ] Alpha\n  - - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    "- [ ] Alpha\n\n  -\n  - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    [
      ["Alpha", null, 1, false],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, false],
      ["Charlie", "Alpha", 2, false],
      ["Delta", null, 1, false],
    ],
  ],
  [
    "> - Alpha\n>   - - Bravo\n>   - Charlie\n> - Delta",
    "> - Alpha\n>\n>   -\n>   - Bravo\n>   - Charlie\n> - Delta",
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "Para\n- - Bravo",
    "Para\n\n-\n- Bravo",
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- - Bravo\n- Charlie",
    "- Alpha\n-\n- Bravo\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - Zulu\n  - - Bravo",
    "- Alpha\n  - Zulu\n  -\n  - Bravo",
    [
      ["Alpha", null, 1, null],
      ["Zulu", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
    ],
  ],
] satisfies readonly (readonly [string, string, readonly GfmItem[]])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab on the inner item of a line of two markers keeps the emptied outer item: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("Bravo");
      const to = from + "Bravo".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from, true)
          : listSelectionTabEdit(before, from, to, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual(items);
      expect(edit.map(from)).toBe(moved.indexOf("Bravo"));
      expect(moved.slice(edit.map(from), edit.map(to))).toBe("Bravo");
    });
  }
}

// On a line of three markers, Shift+Tab on the innermost item, Bravo in `  - - - Bravo`, lifts
// Bravo beside its parent, the middle item, and leaves the line with the two outer markers, a line
// of markers whose last item is empty. Such a line cannot interrupt a paragraph either: right
// after Alpha's words GFM would read the markers as more of them. So where the line's first item
// opens its list right after a paragraph, a blank line, inside the line's quotes, goes before the
// line, as before a single marker; after an item's line at the first level, or after an item
// before the line's first, the line can start, and none goes there. A caret at the start of
// Bravo's words and a selection of them lift Bravo alike and keep the same place and words, where
// `More` typed is the browser's own typing and goes into Bravo's words. GFM reads the editor's
// items after the key (`items`) and after the typing (`typed`).
for (const [before, after, items, typed] of [
  [
    "- Alpha\n  - - - Bravo\n  - Charlie\n- Delta",
    "- Alpha\n\n  - -\n    - Bravo\n  - Charlie\n- Delta",
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n>   - - - Bravo\n>   - Charlie\n> - Delta",
    "> - Alpha\n>\n>   - -\n>     - Bravo\n>   - Charlie\n> - Delta",
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
      ["Delta", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n   1. 1. 1. Bravo\n   2. Charlie",
    "1. Alpha\n\n   1. 1.\n      1. Bravo\n   2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
      ["Charlie", "Alpha", 2, null],
    ],
  ],
  [
    "- [ ] Alpha\n  - - - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    "- [ ] Alpha\n\n  - -\n    - [ ] Bravo\n  - [ ] Charlie\n- [ ] Delta",
    [
      ["Alpha", null, 1, false],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, false],
      ["Charlie", "Alpha", 2, false],
      ["Delta", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, false],
      ["Charlie", "Alpha", 2, false],
      ["Delta", null, 1, false],
    ],
  ],
  [
    "Para\n- - - Bravo",
    "Para\n\n- -\n  - Bravo",
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["MoreBravo", "", 2, null],
    ],
  ],
  [
    "- Alpha\n- - - Bravo\n- Charlie",
    "- Alpha\n- -\n  - Bravo\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
      ["MoreBravo", "", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - Zulu\n  - - - Bravo",
    "- Alpha\n  - Zulu\n  - -\n    - Bravo",
    [
      ["Alpha", null, 1, null],
      ["Zulu", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["Bravo", "", 3, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zulu", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["", "", 3, null],
      ["MoreBravo", "", 3, null],
    ],
  ],
] satisfies readonly (readonly [string, string, readonly GfmItem[], readonly GfmItem[]])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab on the inner item of a line of three markers keeps the line of markers it leaves: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("Bravo");
      const to = from + "Bravo".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from, true)
          : listSelectionTabEdit(before, from, to, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual(items);
      const caret = edit.map(from);
      expect(caret).toBe(moved.indexOf("Bravo"));
      expect(moved.slice(caret, edit.map(to))).toBe("Bravo");
      expect(listTypingEdit(moved, caret, "More")).toBeUndefined();
      expect(gfmItems(`${moved.slice(0, caret)}More${moved.slice(caret)}`)).toEqual(typed);
    });
  }
}

/** The words of each paragraph right in the list item CommonMark reads whose own words are
 *  `words`, or undefined where no item has them. */
function itemParagraphs(markdown: string, words: string): readonly string[] | undefined {
  return firstItem(fromMarkdown(markdown), (item) => itemWords(item) === words)
    ?.children?.filter((child) => child.type === "paragraph")
    .map(paragraphWords);
}

// Shift+Tab lifts an item out of its parent with what follows it there: the later items of its
// list, and the parent's later blocks, such as another sublist or a paragraph, which go in the
// lifted item, where the Proof editor puts them. Each of those blocks' lines moves as far as the
// lifted item's content column stands from the parent's, so the blocks stand as far past the
// lifted item's content column as they stood past the parent's: they stay where they are under a
// parent of the same marker width, and move two columns left under `-   Alpha`. A sublist there
// whose first item cannot interrupt a paragraph, an empty one or one numbered other than 1, would
// come right under the lifted item's words and be more of them: a blank line, inside the line's
// quotes, goes before it, as the editor writes it (`* Bravo\n\n  *`). A parent whose marker ends
// its line has its content one column past the marker, whatever spaces follow it. A line of one
// marker under the parent's later paragraph, which the box reads as an empty item there and GFM
// as that paragraph's underline, goes in the lifted item with it. A caret in Bravo and a selection
// from Alpha's line start into Bravo's words both lift Bravo alone, and each later word keeps its
// characters.
for (const [before, after, items, paragraphs] of [
  [
    "- Alpha\n  - Bravo\n\n  Para",
    "- Alpha\n- Bravo\n\n  Para",
    [
      ["Alpha", null],
      ["Bravo", null],
    ],
    ["Bravo", "Para"],
  ],
  [
    "-   Alpha\n    - Bravo\n\n    Para",
    "-   Alpha\n- Bravo\n\n  Para",
    [
      ["Alpha", null],
      ["Bravo", null],
    ],
    ["Bravo", "Para"],
  ],
  [
    "- Alpha\n  - Bravo\n  1. Charlie\n- Delta",
    "- Alpha\n- Bravo\n  1. Charlie\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["Charlie", "Bravo"],
      ["Delta", null],
    ],
    ["Bravo"],
  ],
  [
    "-  \n  - Bravo\n\n  more",
    "-  \n- Bravo\n\n  more",
    [
      ["", null],
      ["Bravo", null],
    ],
    ["Bravo", "more"],
  ],
  [
    "- Alpha\n  - Bravo\n\n  Para\n  -",
    "- Alpha\n- Bravo\n\n  Para\n  -",
    [
      ["Alpha", null],
      ["Bravo", null],
    ],
    ["Bravo"],
  ],
  [
    "- Alpha\n  - Bravo\n  +\n- Delta",
    "- Alpha\n- Bravo\n\n  +\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    ["Bravo"],
  ],
  [
    "- Alpha\n  - Bravo\n  2. Charlie\n- Delta",
    "- Alpha\n- Bravo\n\n  2. Charlie\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["Charlie", "Bravo"],
      ["Delta", null],
    ],
    ["Bravo"],
  ],
  [
    "> - Alpha\n>   - Bravo\n>   +\n> - Delta",
    "> - Alpha\n> - Bravo\n>\n>   +\n> - Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    ["Bravo"],
  ],
] satisfies readonly (readonly [string, string, MarkdownItems, readonly string[]])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps the parent's later blocks in the lifted item: ${JSON.stringify(before)}`, () => {
      const caret = before.indexOf("Bravo") + 3;
      const edit =
        mode === "caret"
          ? listTabEdit(before, caret, true)
          : listSelectionTabEdit(before, 0, caret, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual(items);
      expect(itemParagraphs(moved, "Bravo")).toEqual(paragraphs);
      for (const word of ["Bravo", "Charlie", "more", "Delta"]) {
        const at = before.indexOf(word);
        if (at !== -1) expect(edit.map(at + 3)).toBe(moved.indexOf(word) + 3);
      }
    });
  }
}

// Where the lifted item's content column stands elsewhere than the parent's, the parent's later
// blocks move with it, so they read in the lifted item as they read in the parent. A lifted
// `1. Bravo` has its content three columns in, so a paragraph, a sublist of tasks or a quote two
// columns in under `- Alpha` goes three columns in, where at two it would end the item and stand
// outside the list; under `1.    Alpha` a paragraph six columns in goes two columns in under a
// lifted `- Bravo`, where at six it would read as indented code. So it is in a quote. GFM reads
// the items (`items`) and the lifted item's blocks (`blocks`). A caret in Bravo and a selection
// from the text's start into Bravo's words alike.
for (const [before, after, items, blocks] of [
  [
    "- Alpha\n  1. Bravo\n\n  para",
    "- Alpha\n1. Bravo\n\n   para",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "para"],
  ],
  [
    "- Alpha\n  1. Bravo\n  - [ ] Charlie\n- Delta",
    "- Alpha\n1. Bravo\n   - [ ] Charlie\n- Delta",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
      ["Charlie", "Bravo", 2, false],
      ["Delta", null, 1, null],
    ],
    ["Bravo", "list"],
  ],
  [
    "- Alpha\n  1. Bravo\n\n  more\n- Delta",
    "- Alpha\n1. Bravo\n\n   more\n- Delta",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
      ["Delta", null, 1, null],
    ],
    ["Bravo", "more"],
  ],
  [
    "- Alpha\n  1. Bravo\n\n  > quote\n  > more",
    "- Alpha\n1. Bravo\n\n   > quote\n   > more",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "blockquote"],
  ],
  [
    "1.    Alpha\n      - Bravo\n\n      Para",
    "1.    Alpha\n- Bravo\n\n  Para",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "Para"],
  ],
  [
    "> - Alpha\n>   1. Bravo\n>\n>   para",
    "> - Alpha\n> 1. Bravo\n>\n>    para",
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Bravo", "para"],
  ],
] satisfies readonly (readonly [string, string, readonly GfmItem[], readonly string[]])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab moves the parent's later blocks to the lifted item's content column: ${JSON.stringify(before)}`, () => {
      const caret = before.indexOf("Bravo") + 3;
      const edit =
        mode === "caret"
          ? listTabEdit(before, caret, true)
          : listSelectionTabEdit(before, 0, caret, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual(items);
      const bravo = firstItem(gfmTree(moved), (item) => itemWords(item) === "Bravo");
      expect(blockWords(bravo)).toEqual(blocks);
      expect(edit.map(caret)).toBe(moved.indexOf("Bravo") + 3);
    });
  }
}

// An empty lifted item that ends its list and holds nothing beyond its marker line, its marker on
// a line of its own or after its parent's, would end at a blank line after it and leave the
// parent's later blocks out of the list. The editor's Shift+Tab keeps them in the lifted item,
// after its empty paragraph, which Markdown cannot write: there the blank lines between the
// item's marker line and the blocks go, so the blocks stay in it at its content column, and GFM
// reads a paragraph there as the item's words (`items`). The lifted item is the first item with
// the words `lifted` names, as CommonMark reads them, and holds the blocks it names. A caret on
// the empty item's line and a selection from Alpha's words to that line lift it alike, and the
// caret ends at the end of its marker line, where `Zed` typed joins that paragraph (`typed`), the
// one way the box's words differ from the editor's there.
for (const [before, after, caret, items, lifted, typed] of [
  [
    "- Alpha\n  -\n\n  Para",
    "- Alpha\n- \n  Para",
    10,
    [
      ["Alpha", null, 1, null],
      ["Para", null, 1, null],
    ],
    ["Para", ["Para"]],
    [
      ["Alpha", null, 1, null],
      ["Zed\nPara", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie",
    "- Alpha\n- Echo\n\n- \n  Para\n- Charlie",
    18,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    ["Para", ["Para"]],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed\nPara", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n> - Echo\n>\n>     - \n>\n>   Para\n> - Charlie",
    "> - Alpha\n> - Echo\n>\n> - \n>   Para\n> - Charlie",
    25,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    ["Para", ["Para"]],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed\nPara", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n2. Echo\n\n   1. \n\n   Para\n3. Charlie",
    "1. Alpha\n2. Echo\n\n1. \n   Para\n3. Charlie",
    21,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    ["Para", ["Para"]],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed\nPara", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- [x] Alpha\n- [x] Echo\n\n    - \n\n  Para\n- [x] Charlie",
    "- [x] Alpha\n- [x] Echo\n\n- \n  Para\n- [x] Charlie",
    26,
    [
      ["Alpha", null, 1, true],
      ["Echo", null, 1, true],
      ["Para", null, 1, null],
      ["Charlie", null, 1, true],
    ],
    ["Para", ["Para"]],
    [
      ["Alpha", null, 1, true],
      ["Echo", null, 1, true],
      ["Zed\nPara", null, 1, null],
      ["Charlie", null, 1, true],
    ],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  ```\n  code\n  ```\n- Charlie",
    "- Alpha\n- Echo\n\n- \n  ```\n  code\n  ```\n- Charlie",
    18,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    ["", ["code"]],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  1. Other\n- Charlie",
    "- Alpha\n- Echo\n\n- \n  1. Other\n- Charlie",
    18,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["", null, 1, null],
      ["Other", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    ["", ["list"]],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed", null, 1, null],
      ["Other", "Zed", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- Echo\n\n    - \n\n  Para\n\n  More\n- Charlie",
    "- Alpha\n- Echo\n\n- \n  Para\n\n  More\n- Charlie",
    18,
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    ["Para", ["Para", "More"]],
    [
      ["Alpha", null, 1, null],
      ["Echo", null, 1, null],
      ["Zed\nPara", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- - \n\n  Para\n- Charlie",
    "- Alpha\n-\n- \n  Para\n- Charlie",
    12,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Para", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    ["Para", ["Para"]],
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Zed\nPara", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
] satisfies readonly (readonly [
  string,
  string,
  number,
  readonly GfmItem[],
  readonly [string, readonly string[]],
  readonly GfmItem[],
])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps the parent's later blocks in an empty lifted item: ${JSON.stringify(before)}`, () => {
      // The empty item's line holds markers alone, after its quotes.
      const lines = before.split("\n");
      const index = lines.findIndex((line) => /^[> ]*(?:(?:[-*]|\d+\.)[ \t]*)+$/.test(line));
      const lineEnd = lines.slice(0, index + 1).join("\n").length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, lineEnd, true)
          : listSelectionTabEdit(before, before.indexOf("Alpha"), lineEnd, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      const [words, blocks] = lifted;
      const item = firstItem(fromMarkdown(moved), (node) => itemWords(node) === words);
      expect(blockWords(item)).toEqual(blocks);
      expect(gfmItems(`${moved.slice(0, caret)}Zed${moved.slice(caret)}`)).toEqual(typed);
    });
  }
}

// A marker that ends its line puts its item's content one column past it, as CommonMark reads it,
// however many spaces follow it. Shift+Tab on such an empty item, whose marker has spaces after it,
// moves what it takes in by that column, not by those spaces: the parent's later blocks move as far
// as that column stands from the parent's, so a paragraph or indented code two or four columns past
// the parent's content column stays as far past the lifted item's, where it would otherwise read as
// code, gain spaces of code, or go further than its place needs; and the later items it takes in go
// one column past its marker. The lifted item is the first item with the words `lifted` names, as
// CommonMark reads them, and holds the blocks it names. A caret at the end of the empty item's line
// and a selection from Alpha's words to that line lift it alike. The caret goes to the item's
// content column, where its absent words start, not the end of its padding.
for (const [before, after, caret, items, lifted] of [
  [
    "- Alpha\n  -    \n\n    Para",
    "- Alpha\n-    \n    Para",
    10,
    [
      ["Alpha", null, 1, null],
      ["Para", null, 1, null],
    ],
    ["Para", ["Para"]],
  ],
  [
    "- Alpha\n  -    \n\n  Para",
    "- Alpha\n-    \n  Para",
    10,
    [
      ["Alpha", null, 1, null],
      ["Para", null, 1, null],
    ],
    ["Para", ["Para"]],
  ],
  [
    "- Alpha\n  -  \n\n      code",
    "- Alpha\n-  \n      code",
    10,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
    ],
    ["", ["code"]],
  ],
  [
    "1. Alpha\n   1.   \n\n     Para",
    "1. Alpha\n1.   \n     Para",
    12,
    [
      ["Alpha", null, 1, null],
      ["Para", null, 1, null],
    ],
    ["Para", ["Para"]],
  ],
  [
    "- Alpha\n  -    \n  - Charlie",
    "- Alpha\n-    \n  - Charlie",
    10,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", "", 2, null],
    ],
    ["", ["list"]],
  ],
  [
    "1. Alpha\n   1.   \n   2. Charlie",
    "1. Alpha\n1.   \n   1. Charlie",
    12,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", "", 2, null],
    ],
    ["", ["list"]],
  ],
] satisfies readonly (readonly [
  string,
  string,
  number,
  readonly GfmItem[],
  readonly [string, readonly string[]],
])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps what an empty lifted item takes in as far past its content column, one past its marker, as it stood past the parent's: ${JSON.stringify(before)}`, () => {
      // The empty item's line holds its marker and the spaces after it alone.
      const lines = before.split("\n");
      const index = lines.findIndex((line) => /^ *(?:-|\d+\.) *$/.test(line));
      const lineEnd = lines.slice(0, index + 1).join("\n").length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, lineEnd, true)
          : listSelectionTabEdit(before, before.indexOf("Alpha"), lineEnd, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      const [words, blocks] = lifted;
      const item = firstItem(fromMarkdown(moved), (node) => itemWords(node) === words);
      expect(blockWords(item)).toEqual(blocks);
    });
  }
}

// A caret anywhere in an empty item's padding stands before its absent words. Shift+Tab keeps the
// padding and puts that caret, or a selection's end there, at the item's content column
// (`wordsPlace`), so `Zed` typed there goes before the padding: the content column stays where it
// was and Charlie stays under the lifted item, as in the editor. A caret, and a selection from
// Alpha's words, at each place from the marker's end to the line's end.
for (const [before, after, typed, caret] of [
  [
    "- Alpha\n  -    \n  - Charlie",
    "- Alpha\n-    \n  - Charlie",
    "- Alpha\n- Zed   \n  - Charlie",
    10,
  ],
  [
    "1. Alpha\n   1.   \n   2. Charlie",
    "1. Alpha\n1.   \n   1. Charlie",
    "1. Alpha\n1. Zed  \n   1. Charlie",
    12,
  ],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab leaves a caret in an empty item's padding where typed words keep its later items: ${JSON.stringify(before)}`, () => {
      const lineStart = before.indexOf("\n") + 1;
      const lineEnd = before.indexOf("\n", lineStart);
      const marker = /^ *(?:-|\d+\.)/.exec(before.slice(lineStart, lineEnd));
      if (marker === null) throw new Error("No empty item marker");
      for (let end = lineStart + marker[0].length; end <= lineEnd; end++) {
        const edit =
          mode === "caret"
            ? listTabEdit(before, end, true)
            : listSelectionTabEdit(before, before.indexOf("Alpha"), end, true);
        if (edit === undefined) throw new Error("The key was not taken");
        const moved = applyEdit(before, edit);
        expect(moved).toBe(after);
        const mapped = edit.map(end);
        const text = typeZed(moved, mapped);
        expect(text).toBe(typed);
        expect(mapped).toBe(caret);
        expect(gfmItems(text)).toEqual([
          ["Alpha", null, 1, null],
          ["Zed", null, 1, null],
          ["Charlie", "Zed", 2, null],
        ]);
      }
    });
  }
}

const engine = createHeadlessProof();

/** The Markdown the Proof editor writes after its own Shift+Tab (`listTabTransaction`) in the
 *  document it opens `markdown` as, with the caret at the start of the first paragraph, in
 *  document order, whose words are `words`. */
async function editorLift(markdown: string, words: string): Promise<string> {
  const proof = await engine;
  const doc = proof.parseMarkdown(markdown);
  let at: number | undefined;
  doc.descendants((node, position) => {
    if (at !== undefined) return false;
    if (node.type.name === "paragraph" && node.textContent === words) at = position + 1;
    return true;
  });
  if (at === undefined) throw new Error(`No paragraph holds ${words}`);
  const selection = TextSelection.create(doc, at);
  const state = EditorState.create({ doc, schema: proof.schema, selection });
  const lift = listTabTransaction(state, true);
  if (lift === undefined || !lift.docChanged)
    throw new Error(`Shift+Tab lifts no item of ${words}`);
  return proof.serializeMarkdown(lift.doc);
}

// An empty task's box alone on its marker line is words to CommonMark, so a blank line after that
// line does not end the task, as it ends an empty item. Shift+Tab on such a task, the last of its
// list, keeps the blank lines between its marker line and the parent's later blocks, which then
// stay in the task after its box, the paragraph CommonMark reads there (`items`). The caret ends
// after the box, and `Zed` typed there is the task's words, with the later paragraph apart from
// them in the task (`typed`), as the editor holds them: GFM reads the items and the task's blocks
// alike in the box's text after the typing and in the Markdown the editor writes after its own
// Shift+Tab on the task that holds `Zed`. A caret on the task's line and a selection from Alpha's
// words to that line lift it alike.
for (const [before, after, caret, items, typed] of [
  [
    "- [ ] Alpha\n- [ ] Echo\n\n    - [ ] \n\n  Para\n- [ ] Charlie",
    "- [ ] Alpha\n- [ ] Echo\n\n- [ ] \n\n  Para\n- [ ] Charlie",
    30,
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["[ ]", null, 1, null],
      ["Charlie", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["Zed", null, 1, false],
      ["Charlie", null, 1, false],
    ],
  ],
  [
    "- [x] Alpha\n- [x] Echo\n\n    - [x] \n\n  Para\n- [x] Charlie",
    "- [x] Alpha\n- [x] Echo\n\n- [x] \n\n  Para\n- [x] Charlie",
    30,
    [
      ["Alpha", null, 1, true],
      ["Echo", null, 1, true],
      ["[x]", null, 1, null],
      ["Charlie", null, 1, true],
    ],
    [
      ["Alpha", null, 1, true],
      ["Echo", null, 1, true],
      ["Zed", null, 1, true],
      ["Charlie", null, 1, true],
    ],
  ],
  [
    "> - [ ] Alpha\n> - [ ] Echo\n>\n>     - [ ] \n>\n>   Para\n> - [ ] Charlie",
    "> - [ ] Alpha\n> - [ ] Echo\n>\n> - [ ] \n>\n>   Para\n> - [ ] Charlie",
    37,
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["[ ]", null, 1, null],
      ["Charlie", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["Zed", null, 1, false],
      ["Charlie", null, 1, false],
    ],
  ],
  [
    "- [ ] Alpha\n- - [ ] \n\n  Para\n- [ ] Charlie",
    "- [ ] Alpha\n-\n- [ ] \n\n  Para\n- [ ] Charlie",
    20,
    [
      ["Alpha", null, 1, false],
      ["", null, 1, null],
      ["[ ]", null, 1, null],
      ["Charlie", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["", null, 1, null],
      ["Zed", null, 1, false],
      ["Charlie", null, 1, false],
    ],
  ],
] satisfies readonly (readonly [
  string,
  string,
  number,
  readonly GfmItem[],
  readonly GfmItem[],
])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps an empty lifted task's blank line before the parent's later blocks: ${JSON.stringify(before)}`, async () => {
      // The task's line holds markers and its box alone, after its quotes.
      const lines = before.split("\n");
      const index = lines.findIndex((line) =>
        /^[> ]*(?:(?:[-*]|\d+\.)[ \t]*)+\[[ x]\][ \t]*$/.test(line)
      );
      const lineEnd = lines.slice(0, index + 1).join("\n").length;
      const box = lines[index].trimEnd().slice(-"[ ]".length);
      const edit =
        mode === "caret"
          ? listTabEdit(before, lineEnd, true)
          : listSelectionTabEdit(before, before.indexOf("Alpha"), lineEnd, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      const task = firstItem(fromMarkdown(moved), (node) => itemWords(node) === box);
      expect(blockWords(task)).toEqual([box, "Para"]);
      const text = typeZed(moved, caret);
      expect(gfmItems(text)).toEqual(typed);
      const editor = await editorLift(typeZed(before, lineEnd), "Zed");
      expect(gfmItems(editor)).toEqual(typed);
      for (const markdown of [text, editor]) {
        const zed = firstItem(gfmTree(markdown), (node) => itemWords(node) === "Zed");
        expect(blockWords(zed)).toEqual(["Zed", "Para"]);
      }
    });
  }
}

// An empty lifted item, one that holds nothing beyond its marker line, would end at a blank line
// after that line and leave the later items of its list, which Shift+Tab puts under it, out of it,
// where they would stand beside it. The editor's Shift+Tab holds them under the lifted item, so
// the blank lines between its marker line and the first of them go, one or more, in a bullet and
// a numbered list and in a quote. A task's box alone on the marker line is words to CommonMark, so
// no blank line ends that task: the blank line stays, and the later item stands under the box's
// paragraph. The caret ends at the end of the lifted item's marker line, where `Zed` typed is its
// words, with the later items under it (`typed`), as in the Markdown the editor writes after its
// own Shift+Tab on the item that holds `Zed`. A caret on the empty item's line and a selection
// from Alpha's words to that line lift it alike. Each row says whether the key takes out the blank
// lines or keeps them (`blanks`).
for (const [blanks, before, after, caret, items, typed] of [
  [
    "takes out",
    "- Alpha\n\n  - \n\n  - Charlie",
    "- Alpha\n\n- \n  - Charlie",
    11,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", "", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", "Zed", 2, null],
    ],
  ],
  [
    "takes out",
    "- Alpha\n\n  - \n\n\n  - Charlie\n  - Delta",
    "- Alpha\n\n- \n  - Charlie\n  - Delta",
    11,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", "", 2, null],
      ["Delta", "", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", "Zed", 2, null],
      ["Delta", "Zed", 2, null],
    ],
  ],
  [
    "takes out",
    "1. Alpha\n\n   1. \n\n   2. Charlie",
    "1. Alpha\n\n1. \n   1. Charlie",
    13,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", "", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", "Zed", 2, null],
    ],
  ],
  [
    "takes out",
    "> - Alpha\n>\n>   - \n>\n>   - Charlie",
    "> - Alpha\n>\n> - \n>   - Charlie",
    16,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", "", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", "Zed", 2, null],
    ],
  ],
  [
    "keeps",
    "- [ ] Alpha\n\n  - [ ] \n\n  - [ ] Charlie",
    "- [ ] Alpha\n\n- [ ] \n\n  - [ ] Charlie",
    19,
    [
      ["Alpha", null, 1, false],
      ["[ ]", null, 1, null],
      ["Charlie", "[ ]", 2, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["Zed", null, 1, false],
      ["Charlie", "Zed", 2, false],
    ],
  ],
] satisfies readonly (readonly [
  "takes out" | "keeps",
  string,
  string,
  number,
  readonly GfmItem[],
  readonly GfmItem[],
])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab ${blanks} the blank lines between an empty lifted item and the first later item it takes in: ${JSON.stringify(before)}`, async () => {
      // The empty item's line holds its marker, and maybe a task's box, alone after its quotes.
      const lines = before.split("\n");
      const index = lines.findIndex((line) =>
        /^[> ]*(?:[-*]|\d+\.)[ \t]*(?:\[[ x]\][ \t]*)?$/.test(line)
      );
      const lineEnd = lines.slice(0, index + 1).join("\n").length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, lineEnd, true)
          : listSelectionTabEdit(before, before.indexOf("Alpha"), lineEnd, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      expect(gfmItems(typeZed(moved, caret))).toEqual(typed);
      const editor = await editorLift(typeZed(before, lineEnd), "Zed");
      expect(gfmItems(editor)).toEqual(typed);
    });
  }
}

// A lifted item whose marker line holds a task's box alone, and so ends with the paragraph
// CommonMark reads there, takes the parent's later list, which cannot interrupt that paragraph:
// the blank lines between the item's line and the list go, and one blank line goes before the
// list, so CommonMark keeps it a list in the item, once. The lift takes out lines before the line
// it puts the blank line before, and the key makes its changes in order of where they start. The
// editor stores `* P\n* \[ ]\n\n  2. x`, and GFM reads the items alike. The caret right after the
// box, which ends its line, gets a space after the box and goes past it, so words typed there are
// the task's (`needsSpaceAt`).
test("Shift+Tab writes one blank line before a later list it keeps in a lifted box", () => {
  const before = "- P\n  - [ ]\n  2. x";
  const caret = before.indexOf("]") + 1;
  const edit = listTabEdit(before, caret, true);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(before, edit);
  expect(moved).toBe("- P\n- [ ] \n\n  2. x");
  expect(edit.map(caret)).toBe("- P\n- [ ] ".length);
  expect(gfmItems(moved)).toEqual([
    ["P", null, 1, null],
    ["[ ]", null, 1, null],
    ["x", "[ ]", 2, null],
  ]);
  expect(gfmItems(typeZed(moved, edit.map(caret)))).toEqual([
    ["P", null, 1, null],
    ["Zed", null, 1, false],
    ["x", "Zed", 2, null],
  ]);
});
