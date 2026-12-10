import { expect, test } from "bun:test";
import { maxBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown } from "mdast-util-from-markdown";

import {
  blockWords,
  firstItem,
  type GfmItem,
  gfmItems,
  itemWords,
  type MarkdownItems,
  markdownItems,
  paragraphWords,
} from "../../__tests__/markdown-list-items";
import { applyEdit, itemDepth } from "./textarea-list-fixture";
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
// list, and the parent's later blocks, such as another sublist or a paragraph. Those blocks move
// by as far as the lifted item's content column stands from the parent's, so they stay in the
// lifted item, where the Proof editor puts them. A parent whose marker ends its line has its
// content one column past the marker, whatever spaces follow it. A caret in Bravo and a selection
// from Alpha's line start into Bravo's words both lift Bravo alone, and each later word keeps its
// characters.
for (const [before, after, items, paragraphs] of [
  [
    "- Alpha\n  1. Bravo\n  - [ ] Charlie\n- Delta",
    "- Alpha\n1. Bravo\n   - [ ] Charlie\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["[ ] Charlie", "Bravo"],
      ["Delta", null],
    ],
    ["Bravo"],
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
    "- Alpha\n  1. Bravo\n\n  more\n- Delta",
    "- Alpha\n1. Bravo\n\n   more\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["Delta", null],
    ],
    ["Bravo", "more"],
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
    "- [ ] Alpha\n- [ ] Echo\n\n    - [ ] \n\n  Para\n- [ ] Charlie",
    "- [ ] Alpha\n- [ ] Echo\n\n- [ ] \n  Para\n- [ ] Charlie",
    30,
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["Para", null, 1, false],
      ["Charlie", null, 1, false],
    ],
    ["[ ]\nPara", ["[ ]\nPara"]],
    [
      ["Alpha", null, 1, false],
      ["Echo", null, 1, false],
      ["Zed\nPara", null, 1, false],
      ["Charlie", null, 1, false],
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
      // The empty item's line holds markers alone, after its quotes, and maybe a box.
      const lines = before.split("\n");
      const index = lines.findIndex((line) =>
        /^[> ]*(?:(?:[-*]|\d+\.)[ \t]*)+(?:\[[ xX]\][ \t]*)?$/.test(line)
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
      const [words, blocks] = lifted;
      const item = firstItem(fromMarkdown(moved), (node) => itemWords(node) === words);
      expect(blockWords(item)).toEqual(blocks);
      expect(gfmItems(`${moved.slice(0, caret)}Zed${moved.slice(caret)}`)).toEqual(typed);
    });
  }
}

/** A key and what the list is after it: its items as `markdownItems` reads them, or `unchanged`
 *  where the selection touches items none of which can move, so the key is taken with no edit. */
type Press = readonly [outdent: boolean, after: MarkdownItems | "unchanged"];

// Tab and Shift+Tab over a selection move every list item it touches, as the Proof editor moves
// the same list and selection. Tab leaves a list's first item and moves the touched items after
// it under the item before them. Shift+Tab leaves an item in no other item, and lifts touched
// nested items out to just after their parent, the parent's later items becoming children of the
// last item lifted. A moved item's children move with it. Each row selects from its first word
// to the end of its last and presses its keys in turn: each key is taken, and the same words
// stay selected.
for (const { text, first, last, presses } of [
  {
    first: "Two",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
        ],
      ],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "One",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
        ],
      ],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "One",
    last: "One",
    presses: [
      [false, "unchanged"],
      [true, "unchanged"],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "Two",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
          ["Four", "Three"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
          ["Four", "Three"],
        ],
      ],
    ],
    text: "- One\n  - Two\n- Three\n  - Four",
  },
  {
    first: "Intro",
    last: "Two",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
        ],
      ],
    ],
    text: "Intro\n\n- One\n- Two",
  },
  {
    first: "B",
    last: "D",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", null],
          ["D", "C"],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
          ["D", null],
        ],
      ],
    ],
    text: "- A\n- B\n\nText\n\n- C\n- D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "A"],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
        ],
      ],
    ],
    text: "1. A\n2. B\n3. C",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
          ["D", "C"],
        ],
      ],
    ],
    text: "- A\n  - B\n  - C\n  - D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
        ],
      ],
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "A"],
        ],
      ],
    ],
    text: "- A\n  - B\n- C",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "B"],
          ["D", null],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", "B"],
          ["D", null],
        ],
      ],
    ],
    text: "- A\n- B\n  - C\n- D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["Own", "B"],
          ["C", null],
          ["D", "C"],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n  - B\n    - Own\n  - C\n  - D\n- Tail",
  },
  {
    first: "B",
    last: "B",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["Own", "B"],
          ["C", "B"],
          ["D", "B"],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n  - B\n    - Own\n  - C\n  - D\n- Tail",
  },
  {
    first: "Alpha",
    last: "Alpha",
    presses: [
      [false, "unchanged"],
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n- - Alpha\n- Tail",
  },
  {
    first: "Beta",
    last: "Beta",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Beta", "Alpha"],
          ["Tail", ""],
        ],
      ],
      [
        true,
        [
          ["", null],
          ["Alpha", ""],
          ["Beta", ""],
          ["Tail", ""],
        ],
      ],
    ],
    text: "- - Alpha\n  - Beta\n  - Tail",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - Alpha\n  > - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", "Alpha"],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - Alpha\n  > - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        false,
        [
          ["", null],
          ["", ""],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - - Alpha\n  >   - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        true,
        [
          ["", null],
          ["", ""],
          ["Alpha", ""],
          ["Bravo", ""],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - - Alpha\n  >   - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        true,
        [
          ["", null],
          ["Alpha", null],
          ["Bravo", null],
          ["Charlie", "Bravo"],
          ["Delta", null],
        ],
      ],
    ],
    text: "> - - Alpha\n>   - Bravo\n>   - Charlie\n> - Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        false,
        [
          ["Alpha", null],
          ["Bravo", "Alpha"],
          ["Charlie", "Alpha"],
          ["Delta", null],
        ],
      ],
    ],
    text: "> - Alpha\n > - Bravo\n> - Charlie\n> - Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        true,
        [
          ["Alpha", null],
          ["Bravo", null],
          ["[ ] Charlie", null],
          ["Delta", null],
        ],
      ],
    ],
    text: "- Alpha\n  1. Bravo\n  - [ ] Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Alpha",
    presses: [
      [false, "unchanged"],
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n- 1. Alpha\n- Tail",
  },
  {
    first: "Alpha",
    last: "Alpha",
    presses: [
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "1. A\n2. - Alpha\n3. Tail",
  },
  {
    first: "A",
    last: "Alpha",
    presses: [
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n- - Alpha\n- Tail",
  },
] satisfies readonly { first: string; last: string; presses: readonly Press[]; text: string }[]) {
  test(`selection moves as in the editor: ${JSON.stringify(text)} ${first}..${last}`, () => {
    let before: string = text;
    let from = text.indexOf(first);
    let to = text.indexOf(last, from) + last.length;
    for (const [outdent, after] of presses) {
      const edit = listSelectionTabEdit(before, from, to, outdent);
      expect(edit).toBeDefined();
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      if (after === "unchanged") {
        expect([edit.start, edit.end, edit.replacement]).toEqual([from, from, ""]);
        expect(moved).toBe(before);
      } else expect(markdownItems(moved)).toEqual(after);
      from = edit.map(from);
      to = edit.map(to);
      expect(moved.slice(from, to)).toStartWith(first);
      expect(moved.slice(from, to)).toEndWith(last);
      before = moved;
    }
  });
}

// Tab over numbered items under an item with no numbered sublist opens one at 1. An empty item
// there cannot interrupt the item's paragraph and becomes more of its words, so the next item
// opens the list at 1 too; an item that opens with a bullet, `1. - `, can interrupt it and opens
// the list, so the next item joins it and keeps its number. The rows pin the numbering, read with
// GFM: until words are typed, GFM reads the moved empty items under Alpha's words otherwise than
// the editor, which writes a blank line before them, R7's difference (2).
for (const [before, after, items] of [
  [
    "1. Alpha\n2. - \n3. Charlie",
    "1. Alpha\n   1. - \n   3. Charlie",
    [
      ["Alpha", null, 1, null],
      ["-", "Alpha", 2, null],
      ["Charlie", "Alpha", 2, null],
    ],
  ],
  [
    "1. Alpha\n2. \n3. Charlie",
    "1. Alpha\n   1. \n   1. Charlie",
    [
      ["Alpha\n1.", null, 1, null],
      ["Charlie", "Alpha\n1.", 2, null],
    ],
  ],
] as const) {
  test(`Tab over numbered items opens their list where the first can interrupt the paragraph: ${JSON.stringify(before)}`, () => {
    const edit = listSelectionTabEdit(before, before.indexOf("2."), before.length, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(gfmItems(moved)).toEqual(items);
  });
}

// The editor has no place inside a picture, so an end of a selection inside one stands at its
// nearer edge for the moves: before a picture that opens an item's words, which holds none of
// them, and after a picture that ends them, which holds none of the words after it. So a selection
// from Two's words to inside the start of Three's picture moves Two alone, as one to inside the
// end of One's moves Two alone. One that ends inside the end of Three's picture holds Three's words
// and moves Three too. After the key each end stays where the person put it, moved only with the
// text the key changes.
for (const [before, from, to, outdent, after, items, ends] of [
  [
    "- One\n- Two\n- ![alt](https://example.com/a.png) Three",
    8,
    21,
    false,
    "- One\n  - Two\n- ![alt](https://example.com/a.png) Three",
    [
      ["One", null],
      ["Two", "One"],
      [" Three", null],
    ],
    [10, 23],
  ],
  [
    "- One\n- Two\n- ![alt](https://example.com/a.png) Three",
    8,
    45,
    false,
    "- One\n  - Two\n  - ![alt](https://example.com/a.png) Three",
    [
      ["One", null],
      ["Two", "One"],
      [" Three", "One"],
    ],
    [10, 49],
  ],
  [
    "- P\n  - One ![alt](https://example.com/a.png)\n  - Two",
    40,
    53,
    true,
    "- P\n  - One ![alt](https://example.com/a.png)\n- Two",
    [
      ["P", null],
      ["One ", "P"],
      ["Two", null],
    ],
    [40, 51],
  ],
] satisfies readonly (readonly [
  string,
  number,
  number,
  boolean,
  string,
  MarkdownItems,
  readonly [number, number],
])[]) {
  test(`a selection ending inside a picture moves the items up to its nearer edge: ${JSON.stringify(before)} ${from}..${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect([edit.map(from), edit.map(to)]).toEqual(ends);
  });
}

// The editor holds a character reference as the one character it stands for, so an end of a
// selection inside one stands at its nearer edge, before it where both are as near, for the moves,
// and stays where the person put it after the key. A selection from inside the end of Bravo's
// `&amp;` to Charlie's words holds none of Bravo's words and lifts Charlie alone; one from inside
// its start holds Bravo's `&` and lifts Bravo too.
for (const [before, from, to, after, items, ends] of [
  [
    "- Alpha\n  - Bravo &amp;\n  - Charlie",
    22,
    30,
    "- Alpha\n  - Bravo &amp;\n- Charlie",
    [
      ["Alpha", null],
      ["Bravo &", "Alpha"],
      ["Charlie", null],
    ],
    [22, 28],
  ],
  [
    "- Alpha\n  - Bravo &amp;\n  - Charlie",
    19,
    30,
    "- Alpha\n- Bravo &amp;\n- Charlie",
    [
      ["Alpha", null],
      ["Bravo &", null],
      ["Charlie", null],
    ],
    [17, 26],
  ],
] satisfies readonly (readonly [
  string,
  number,
  number,
  string,
  MarkdownItems,
  readonly [number, number],
])[]) {
  test(`a selection end inside a character reference moves the items up to its nearer edge: ${JSON.stringify(before)} ${from}..${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, true);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect([edit.map(from), edit.map(to)]).toEqual(ends);
  });
}

// The editor has no place in a mark's delimiters: an end in a mark's closing delimiters, or at
// the end of its marked words, stands at the end of the mark, and one in its opening delimiters,
// or at the start of its words, at its start. So a selection from inside the closing delimiters
// of the link, full reference link, strong or code span that ends Bravo's words, the link's
// address and the reference's label included, to Charlie's words holds none of Bravo's words, and
// Shift+Tab lifts Charlie alone; a selection from Bravo's words to just inside Charlie's opening
// delimiters holds none of Charlie's words, and Shift+Tab lifts Bravo alone. The ends stay where
// the person put them.
for (const [before, from, to, after, items, ends] of [
  [
    "- Alpha\n  - Bravo [link text](https://example.com)\n    - Charlie\n  - Delta\n- Echo",
    32,
    60,
    "- Alpha\n  - Bravo [link text](https://example.com)\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [32, 58],
  ],
  [
    "- Alpha\n  - Bravo [link text](https://example.com)\n    - Charlie\n  - Delta\n- Echo",
    28,
    60,
    "- Alpha\n  - Bravo [link text](https://example.com)\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [28, 58],
  ],
  [
    "- Alpha\n  - Bravo **Bold text**\n    - Charlie\n  - Delta\n- Echo",
    30,
    41,
    "- Alpha\n  - Bravo **Bold text**\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [30, 39],
  ],
  [
    "- Alpha\n  - Bravo **Bold text**\n    - Charlie\n  - Delta\n- Echo",
    29,
    41,
    "- Alpha\n  - Bravo **Bold text**\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [29, 39],
  ],
  [
    "- Alpha\n  - Bravo `code text`\n    - Charlie\n  - Delta\n- Echo",
    28,
    39,
    "- Alpha\n  - Bravo `code text`\n  - Charlie\n  - Delta\n- Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [28, 37],
  ],
  [
    "1. Alpha\n   1. Bravo `code text`\n      1. Charlie\n   2. Delta\n2. Echo",
    31,
    45,
    "1. Alpha\n   1. Bravo `code text`\n   1. Charlie\n   2. Delta\n2. Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [31, 42],
  ],
  [
    "1. Alpha\n   1. Bravo `code text`\n      1. Charlie\n   2. Delta\n2. Echo",
    31,
    58,
    "1. Alpha\n   1. Bravo `code text`\n   1. Charlie\n2. Delta\n2. Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", null],
      ["Echo", null],
    ],
    [31, 52],
  ],
  [
    "1. Alpha\n   1. Bravo `code text`\n      1. Charlie\n   2. Delta\n2. Echo",
    31,
    67,
    "1. Alpha\n   1. Bravo `code text`\n   1. Charlie\n2. Delta\n2. Echo",
    [
      ["Alpha", null],
      ["Bravo code text", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", null],
      ["Echo", null],
    ],
    [31, 61],
  ],
  [
    "- Alpha\n  - Bravo\n  - **Charlie**\n- Delta",
    14,
    23,
    "- Alpha\n- Bravo\n  - **Charlie**\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    [12, 21],
  ],
  [
    "- Alpha\n  - Bravo\n  - [Charlie](https://example.com)\n- Delta",
    14,
    23,
    "- Alpha\n- Bravo\n  - [Charlie](https://example.com)\n- Delta",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    [12, 21],
  ],
  [
    "- Alpha\n  - Bravo [a][reference]\n    - Charlie\n  - Delta\n- Echo\n\n[reference]: https://example.com",
    21,
    42,
    "- Alpha\n  - Bravo [a][reference]\n  - Charlie\n  - Delta\n- Echo\n\n[reference]: https://example.com",
    [
      ["Alpha", null],
      ["Bravo ", "Alpha"],
      ["Charlie", "Alpha"],
      ["Delta", "Alpha"],
      ["Echo", null],
    ],
    [21, 40],
  ],
  [
    "- Alpha\n  - Bravo\n  - [Charlie][r]\n- Delta\n\n[r]: https://example.com",
    14,
    23,
    "- Alpha\n- Bravo\n  - [Charlie][r]\n- Delta\n\n[r]: https://example.com",
    [
      ["Alpha", null],
      ["Bravo", null],
      ["", "Bravo"],
      ["Delta", null],
    ],
    [12, 21],
  ],
] satisfies readonly (readonly [
  string,
  number,
  number,
  string,
  MarkdownItems,
  readonly [number, number],
])[]) {
  test(`Shift+Tab reads a selection end in a mark's delimiters at the mark's edge: ${JSON.stringify(before)} ${from}..${to}`, () => {
    const edit = listSelectionTabEdit(before, from, to, true);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect([edit.map(from), edit.map(to)]).toEqual(ends);
  });
}

/** The items One to Four after a key that moves Two alone: Tab puts it under One, and Shift+Tab
 *  lifts it out of One with Three under it. CommonMark without GFM, which `markdownItems` reads,
 *  takes a task's box as the first of an item's words; `box` is that box. */
function twoAlone(outdent: boolean, box: string): MarkdownItems {
  const one = `${box}One`;
  const two = `${box}Two`;
  const three = `${box}Three`;
  const four = `${box}Four`;
  if (outdent) {
    return [
      [one, null],
      [two, null],
      [three, two],
      [four, null],
    ];
  }
  return [
    [one, null],
    [two, one],
    [three, null],
    [four, null],
  ];
}

// A selection touches an item only where it holds part of the item's words, as the Proof editor's
// `touchesParagraph` reads a paragraph: the item's marker, a task's box and the line break before
// the item are no words. Shift+ArrowDown from the start of Two's words ends the selection at the
// start of Three's words, where the editor moves Two alone, as it does for a selection that ends
// inside Three's marker or box or at its line's start. Each row selects from the start of Two's
// words to where each of its stops starts, and the key keeps the selection from the start of
// Two's words to as far before Three's words.
for (const { after, box, outdent, stops, text } of [
  {
    after: "- One\n  - Two\n- Three\n- Four",
    box: "",
    outdent: false,
    stops: ["Three", " Three", "- Three"],
    text: "- One\n- Two\n- Three\n- Four",
  },
  {
    after: "1. One\n   1. Two\n3. Three\n4. Four",
    box: "",
    outdent: false,
    stops: ["Three", ". Three"],
    text: "1. One\n2. Two\n3. Three\n4. Four",
  },
  {
    after: "- [ ] One\n  - [ ] Two\n- [ ] Three\n- [ ] Four",
    box: "[ ] ",
    outdent: false,
    stops: ["Three", " Three", "] Three", "[ ] Three"],
    text: "- [ ] One\n- [ ] Two\n- [ ] Three\n- [ ] Four",
  },
  {
    after: "> - One\n>   - Two\n> - Three\n> - Four",
    box: "",
    outdent: false,
    stops: ["Three", " Three", "- Three", "> - Three"],
    text: "> - One\n> - Two\n> - Three\n> - Four",
  },
  {
    after: "- One\n- Two\n  - Three\n- Four",
    box: "",
    outdent: true,
    stops: ["Three", " Three", "- Three"],
    text: "- One\n  - Two\n  - Three\n- Four",
  },
  {
    after: "1. One\n1. Two\n   1. Three\n2. Four",
    box: "",
    outdent: true,
    stops: ["Three", ". Three"],
    text: "1. One\n   1. Two\n   2. Three\n2. Four",
  },
  {
    after: "- [ ] One\n- [ ] Two\n  - [ ] Three\n- [ ] Four",
    box: "[ ] ",
    outdent: true,
    stops: ["Three", " Three", "] Three", "[ ] Three"],
    text: "- [ ] One\n  - [ ] Two\n  - [ ] Three\n- [ ] Four",
  },
  {
    after: "> - One\n> - Two\n>   - Three\n> - Four",
    box: "",
    outdent: true,
    stops: ["Three", " Three", "- Three"],
    text: "> - One\n>   - Two\n>   - Three\n> - Four",
  },
] as const) {
  for (const stop of stops) {
    test(`a selection ending where ${JSON.stringify(stop)} starts moves Two alone: ${JSON.stringify(text)}`, () => {
      const from = text.indexOf("Two");
      const to = text.indexOf(stop, from);
      const edit = listSelectionTabEdit(text, from, to, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(text, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual(twoAlone(outdent, box));
      expect(edit.map(from)).toBe(moved.indexOf("Two"));
      // An end before Three's words, on its line, goes to their start, as the editor's would.
      expect(edit.map(to)).toBe(moved.indexOf("Three"));
    });
  }
}

// The editor has no selectable marker: both ends of a marker-only selection stand at the
// item's words, where the caret moves that item. The source selection stays on the moved line.
for (const { box, flat, nested } of [
  {
    box: "",
    flat: "- One\n- Two\n- Three",
    nested: "- One\n  - Two\n- Three",
  },
  {
    box: "[ ] ",
    flat: "- [ ] One\n- [ ] Two\n- [ ] Three",
    nested: "- [ ] One\n  - [ ] Two\n- [ ] Three",
  },
  {
    box: "",
    flat: "> - One\n> - Two\n> - Three",
    nested: "> - One\n>   - Two\n> - Three",
  },
] as const) {
  for (const [outdent, before, after] of [
    [false, flat, nested],
    [true, nested, flat],
  ] as const) {
    test(`a marker-only selection moves Two with ${outdent ? "Shift+Tab" : "Tab"}: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("\n") + 1;
      const to = before.indexOf("Two");
      const edit = listSelectionTabEdit(before, from, to, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(markdownItems(moved)).toEqual([
        [`${box}One`, null],
        [`${box}Two`, outdent ? null : `${box}One`],
        [`${box}Three`, null],
      ]);
      expect(moved.lastIndexOf("\n", edit.map(from) - 1)).toBe(
        moved.lastIndexOf("\n", moved.indexOf("Two") - 1)
      );
      expect(edit.map(to)).toBe(moved.indexOf("Two"));
    });
  }
}

// An end in the next item's marker maps to its word start, which holds none of its words, and
// goes there after the key, as the editor's would.
for (const [before, outdent, after, items] of [
  [
    "- Zero\n- One\n- Two\n- Three",
    false,
    "- Zero\n  - One\n- Two\n- Three",
    [
      ["Zero", null],
      ["One", "Zero"],
      ["Two", null],
      ["Three", null],
    ],
  ],
  [
    "- Zero\n  - One\n  - Two",
    true,
    "- Zero\n- One\n  - Two",
    [
      ["Zero", null],
      ["One", null],
      ["Two", "One"],
    ],
  ],
] satisfies readonly (readonly [string, boolean, string, MarkdownItems])[]) {
  test(`a selection from One's words to the next item's marker moves One alone: ${JSON.stringify(before)}`, () => {
    const from = before.indexOf("One") + 1;
    const to = before.indexOf("- Two") + 1;
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect(edit.map(from)).toBe(moved.indexOf("One") + 1);
    expect(edit.map(to)).toBe(moved.indexOf("Two"));
  });
}

// The outer of two markers that share a line opens its item with no words, and the editor gives
// that item one place, before the inner item. An end at the line's start, or right after the
// first marker, stands at that place; only an end past it, inside the inner marker, stands at the
// inner item's words. So a selection from the line's start to the end of Alpha moves the outer
// item, Alpha in it, as the editor moves it.
for (const [before, from, to, outdent, after, items] of [
  [
    "- A\n- - Alpha\n- Tail",
    4,
    13,
    false,
    "- A\n  - - Alpha\n- Tail",
    [
      ["A", null],
      ["", "A"],
      ["Alpha", ""],
      ["Tail", null],
    ],
  ],
  [
    "- P\n  - A\n  - - Alpha\n  - Tail",
    10,
    21,
    true,
    "- P\n  - A\n- - Alpha\n  - Tail",
    [
      ["P", null],
      ["A", "P"],
      ["", null],
      ["Alpha", ""],
      ["Tail", ""],
    ],
  ],
] satisfies readonly (readonly [string, number, number, boolean, string, MarkdownItems])[]) {
  test(`a selection from the start of a line of markers moves its outer item: ${JSON.stringify(before)}`, () => {
    const edit = listSelectionTabEdit(before, from, to, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(markdownItems(moved)).toEqual(items);
    expect(edit.map(to)).toBe(moved.indexOf("Alpha") + "Alpha".length);
  });
}

// CommonMark reads `- - ` under A as an item whose words are `-`. An end at its line's start
// stands at the start of those words and holds none of them, so the selection touches A alone,
// which is in no other item: Shift+Tab is taken and moves nothing.
test("a selection ending at the start of a line of markers leaves that line's item", () => {
  const text = "- A\n  - - \n  - Tail";
  const edit = listSelectionTabEdit(text, 0, 4, true);
  if (edit === undefined) throw new Error("The key was not taken");
  expect([edit.start, edit.end, edit.replacement]).toEqual([2, 2, ""]);
});

// GFM's words start one space or tab after a task's box, so of the two spaces after Three's box
// the second is the first of Three's words. A selection from the start of Two's words to Three's
// line start, into its box or to the space after it, ends before them: Tab moves Two alone, and
// the end goes to the start of Three's words, the second space, as the editor's would.
for (const stop of ["- [ ]  Three", "]  Three", "  Three"]) {
  test(`a selection ending where ${JSON.stringify(stop)} starts leaves a task whose words start with a space`, () => {
    const text = "- [ ] One\n- [ ] Two\n- [ ]  Three\n- [ ] Four";
    const from = text.indexOf("Two");
    const to = text.indexOf(stop, from);
    const edit = listSelectionTabEdit(text, from, to, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(text, edit);
    expect(moved).toBe("- [ ] One\n  - [ ] Two\n- [ ]  Three\n- [ ] Four");
    expect(edit.map(from)).toBe(moved.indexOf("Two"));
    expect(edit.map(to)).toBe(moved.indexOf(" Three"));
  });
}

// A line that only looks like a marker is no item: a list that starts at 2 cannot interrupt a
// paragraph, so CommonMark reads `2.` under A as more of A's words. An end at that line's start
// stays inside those words, so Tab moves A and B under Z.
test("a selection starting on a line that only looks like a marker keeps its start", () => {
  const text = "- Z\n- A\n  2.\n- B";
  const from = text.indexOf("2.") - 2;
  const edit = listSelectionTabEdit(text, from, text.length, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  expect(moved).toBe("- Z\n  - A\n    2.\n  - B");
  expect(markdownItems(moved)).toEqual([
    ["Z", null],
    ["A\n2.", "Z"],
    ["B", "Z"],
  ]);
  expect(edit.map(from)).toBe(moved.indexOf("\n    2.") + 1);
});

/** A box's text whose lines are `rows`, each after `prefix`, the quotes its list stands in. */
function quotedLines(prefix: string, ...rows: string[]): string {
  return rows.map((row) => prefix + row).join("\n");
}

// A task's box can end its line, and the task's words then start on the next line.
for (const [prefix, boxLine, words] of [
  ["", "- [ ]", "[ ]\nThree"],
  ["> ", "- [x] ", "[x]\nThree"],
] as const) {
  test(`a selection ending where a task's words start under its box moves Two alone: ${JSON.stringify(prefix + boxLine)}`, () => {
    const text = quotedLines(prefix, "- [ ] One", "- [ ] Two", boxLine, "  Three", "- [ ] Four");
    const from = text.indexOf("Two");
    const to = text.indexOf("Three");
    const edit = listSelectionTabEdit(text, from, to, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(text, edit);
    expect(moved).toBe(
      quotedLines(prefix, "- [ ] One", "  - [ ] Two", boxLine, "  Three", "- [ ] Four")
    );
    expect(markdownItems(moved)).toEqual([
      ["[ ] One", null],
      ["[ ] Two", "[ ] One"],
      [words, null],
      ["[ ] Four", null],
    ]);
    expect(edit.map(from)).toBe(moved.indexOf("Two"));
    expect(edit.map(to)).toBe(moved.indexOf("Three"));
  });
}

// A selection that starts at the end of an item's words holds none of them, so it leaves that
// item: Tab moves Three alone, under Two.
test("a selection that starts at the end of an item's words leaves that item", () => {
  const text = "- One\n- Two\n- Three\n- Four";
  const from = text.indexOf("Two") + "Two".length;
  const to = text.indexOf("Three") + "Three".length;
  const edit = listSelectionTabEdit(text, from, to, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  expect(moved).toBe("- One\n- Two\n  - Three\n- Four");
  expect(markdownItems(moved)).toEqual([
    ["One", null],
    ["Two", null],
    ["Three", "Two"],
    ["Four", null],
  ]);
  expect(edit.map(from)).toBe(moved.indexOf("Two") + "Two".length);
  expect(edit.map(to)).toBe(moved.indexOf("Three") + "Three".length);
});

// A selection over paragraphs alone touches no list item, so the browser keeps Tab and moves
// the focus.
test("a selection that touches no list item leaves Tab to the browser", () => {
  const text = "Intro\n\nMore\n\n- One";
  const to = text.indexOf("More") + "More".length;
  expect(listSelectionTabEdit(text, 0, to, false)).toBeUndefined();
});

// A bare marker nested on the line after its parent's words is no list item to CommonMark, but a
// selection over it moves it as the caret does (`listTabEdit`), and keeps the same text selected.
test("a selection moves a bare nested marker as the caret does", () => {
  const flat = "- Parent\n-";
  const nested = "- Parent\n  -";
  for (const [before, outdent, after] of [
    [flat, false, nested],
    [nested, true, flat],
  ] as const) {
    const edit = listSelectionTabEdit(before, before.indexOf("Parent"), before.length, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect([edit.map(before.indexOf("Parent")), edit.map(before.length)]).toEqual([
      after.indexOf("Parent"),
      after.length,
    ]);
  }
});

// Lists, items and quotes count toward the editor's shared block limit. Tab may reach the limit,
// but not cross it, including when only a descendant would cross it or no parent item exists.
for (const [levels, child, quotes, moves] of [
  [maxBlockNesting / 2 - 1, false, 0, true],
  [maxBlockNesting / 2 - 1, true, 0, false],
  [maxBlockNesting / 2, false, 0, false],
  [maxBlockNesting / 2 - 1, false, 2, false],
  [maxBlockNesting / 2 - 2, true, 2, false],
  [1, false, maxBlockNesting - 2, false],
  [1, false, maxBlockNesting - 4, true],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Tab nesting: ${levels} levels, child ${child}, ${quotes} quotes`, () => {
      const prefix = "> ".repeat(quotes);
      const lines = Array.from(
        { length: levels },
        (_, index) => `${prefix}${"  ".repeat(index)}- Level${index}`
      );
      lines.push(`${prefix}${"  ".repeat(levels - 1)}- Target`);
      if (child) lines.push(`${prefix}${"  ".repeat(levels)}- Child`);
      const before = lines.join("\n");
      const from = before.indexOf("Target");
      const to = from + "Target".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from + 3, false)
          : listSelectionTabEdit(before, from, to, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const after = applyEdit(before, edit);
      expect(itemDepth(after, "Target")).toBe(levels + Number(moves));
      if (child) expect(itemDepth(after, "Child")).toBe(levels + 1);
      if (moves)
        expect(after).toBe(
          `${lines.slice(0, -1).join("\n")}\n${prefix}${"  ".repeat(levels)}- Target`
        );
      else expect(after).toBe(before);
      expect(after.slice(edit.map(from), edit.map(to))).toBe("Target");
      expect(edit.map(from + 3)).toBe(after.indexOf("Target") + 3);

      const lift =
        mode === "caret"
          ? listTabEdit(before, from + 3, true)
          : listSelectionTabEdit(before, from, to, true);
      if (lift === undefined) throw new Error("The lift key was not taken");
      const lifted = applyEdit(before, lift);
      const liftedLines = lines.slice(0, levels);
      liftedLines.push(`${prefix}${"  ".repeat(Math.max(0, levels - 2))}- Target`);
      if (child) liftedLines.push(`${prefix}${"  ".repeat(levels - 1)}- Child`);
      expect(lifted).toBe(liftedLines.join("\n"));
      expect(itemDepth(lifted, "Target")).toBe(Math.max(1, levels - 1));
      if (child) expect(itemDepth(lifted, "Child")).toBe(levels);
      expect(lift.map(from + 3)).toBe(lifted.indexOf("Target") + 3);
      expect(lifted.slice(lift.map(from), lift.map(to))).toBe("Target");
    });
  }
}

// An empty item holds one place, after its marker, as an empty paragraph does in the Proof
// editor. An end at the item's line start maps to that place, and goes there after the key, so
// both it and an end after the marker touch the empty item. Tab moves First and the empty item
// under Zero.
for (const prefix of ["", "> "]) {
  test(`a selection ending at an empty item's line start or after its marker includes it: ${JSON.stringify(prefix)}`, () => {
    const before = quotedLines(prefix, "- Parent", "  - Zero", "  - First", "  - ", "  - Tail");
    const from = before.indexOf("First");
    const tab = (to: number) => {
      const edit = listSelectionTabEdit(before, from, to, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const after = applyEdit(before, edit);
      expect(edit.map(from)).toBe(after.indexOf("First"));
      return { after, to: edit.map(to) };
    };
    const atLineStart = tab(before.indexOf(`\n${prefix}  - \n`) + 1);
    expect(atLineStart.after).toBe(
      quotedLines(prefix, "- Parent", "  - Zero", "    - First", "    - ", "  - Tail")
    );
    expect(markdownItems(atLineStart.after)).toEqual([
      ["Parent", null],
      ["Zero", "Parent"],
      ["First", "Zero"],
      ["", "Zero"],
      ["Tail", "Parent"],
    ]);
    expect(atLineStart.to).toBe(
      atLineStart.after.indexOf(`\n${prefix}    - \n`) + `\n${prefix}    - `.length
    );
    const afterMarker = tab(before.indexOf(`\n${prefix}  - Tail`));
    expect(afterMarker.after).toBe(
      quotedLines(prefix, "- Parent", "  - Zero", "    - First", "    - ", "  - Tail")
    );
    expect(markdownItems(afterMarker.after)).toEqual([
      ["Parent", null],
      ["Zero", "Parent"],
      ["First", "Zero"],
      ["", "Zero"],
      ["Tail", "Parent"],
    ]);
    expect(afterMarker.to).toBe(afterMarker.after.indexOf(`\n${prefix}  - Tail`));
  });
}
