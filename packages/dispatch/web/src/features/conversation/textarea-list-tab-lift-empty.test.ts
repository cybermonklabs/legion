/**
 * Shift+Tab's lift of an empty item and of an empty task: what it takes in, the blank lines it
 * keeps or takes out, and where it leaves the caret.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  commonMarkTree,
  firstItem,
  type GfmItem,
  gfmItems,
  gfmTree,
  itemWords,
} from "../../__tests__/markdown-list-items";
import { editMade } from "./textarea-list-edits";
import { editorTab, typeZed } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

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
    "1. Alpha\n2. Echo\n\n3. \n   Para\n3. Charlie",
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
      const moved = editMade(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      const [words, blocks] = lifted;
      const item = firstItem(commonMarkTree(moved), (node) => itemWords(node) === words);
      expect(blockWords(item)).toEqual(blocks);
      expect(gfmItems(typeZed(moved, caret))).toEqual(typed);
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
    "- Alpha\n- \n    Para",
    10,
    [
      ["Alpha", null, 1, null],
      ["Para", null, 1, null],
    ],
    ["Para", ["Para"]],
  ],
  [
    "- Alpha\n  -    \n\n  Para",
    "- Alpha\n- \n  Para",
    10,
    [
      ["Alpha", null, 1, null],
      ["Para", null, 1, null],
    ],
    ["Para", ["Para"]],
  ],
  [
    "- Alpha\n  -  \n\n      code",
    "- Alpha\n- \n      code",
    10,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
    ],
    ["", ["code"]],
  ],
  [
    "1. Alpha\n   1.   \n\n     Para",
    "1. Alpha\n2. \n     Para",
    12,
    [
      ["Alpha", null, 1, null],
      ["Para", null, 1, null],
    ],
    ["Para", ["Para"]],
  ],
  [
    "- Alpha\n  -    \n  - Charlie",
    "- Alpha\n- \n  - Charlie",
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
    "1. Alpha\n2. \n   1. Charlie",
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
      const moved = editMade(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      const [words, blocks] = lifted;
      const item = firstItem(commonMarkTree(moved), (node) => itemWords(node) === words);
      expect(blockWords(item)).toEqual(blocks);
    });
  }
}

// A caret anywhere in an empty item's padding stands before its absent words. Shift+Tab writes
// one space after its marker and puts that caret, or a selection's end, past it (`wordsPlace`),
// so typed words keep Charlie under the lifted item. Every place from the marker's end to the
// line's end is tested, alone and in a selection from Alpha's words.
for (const [before, after, typed, caret] of [
  ["- Alpha\n  -    \n  - Charlie", "- Alpha\n- \n  - Charlie", "- Alpha\n- Zed\n  - Charlie", 10],
  [
    "1. Alpha\n   1.   \n   2. Charlie",
    "1. Alpha\n2. \n   1. Charlie",
    "1. Alpha\n2. Zed\n   1. Charlie",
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
        const moved = editMade(before, edit);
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
      const moved = editMade(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      const task = firstItem(commonMarkTree(moved), (node) => itemWords(node) === box);
      expect(blockWords(task)).toEqual([box, "Para"]);
      const text = typeZed(moved, caret);
      expect(gfmItems(text)).toEqual(typed);
      const editor = (await editorTab(typeZed(before, lineEnd), true, ["Zed", 0])) ?? "";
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
    "1. Alpha\n\n2. \n   1. Charlie",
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
      const moved = editMade(before, edit);
      expect(moved).toBe(after);
      expect(edit.map(lineEnd)).toBe(caret);
      expect(gfmItems(moved)).toEqual(items);
      expect(gfmItems(typeZed(moved, caret))).toEqual(typed);
      const editor = (await editorTab(typeZed(before, lineEnd), true, ["Zed", 0])) ?? "";
      expect(gfmItems(editor)).toEqual(typed);
    });
  }
}

// A lifted item whose marker line holds a task's box alone takes the parent's later list only
// without a new blank line. GFM would read `2. x` as more of the box's paragraph, so the read-back
// refuses the lift: the text and the caret after the box stay.
test("Shift+Tab refuses a lifted box whose later list would become its words", () => {
  const before = "- P\n  - [ ]\n  2. x";
  const caret = before.indexOf("]") + 1;
  const edit = listTabEdit(before, caret, true);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(editMade(before, edit)).toBe(before);
  expect(edit.map(caret)).toBe(caret);
});
