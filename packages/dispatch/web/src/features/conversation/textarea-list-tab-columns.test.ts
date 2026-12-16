/**
 * The columns Tab and Shift+Tab write on the lines they move: a tab after a marker or a quote's
 * `>` written as spaces of its width, an empty item's padding, a task's tab separator, and the
 * indent of a moved line outside code and HTML.
 */

import { expect, test } from "bun:test";

import { blockValues, codeValues, gfmItems, outline } from "../../__tests__/markdown-list-items";
import { joinEdits } from "./textarea-list-edits";
import { applyEdit, expectMarked, itemDepth, markedBox } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

test("a replaced empty marker maps its end past the writer's inserted space", () => {
  const edit = joinEdits("2.", 0, 2, [
    { end: 2, start: 0, text: "1." },
    { end: 2, start: 2, text: " " },
  ]);
  expect(edit.replacement).toBe("1. ");
  expect(edit.map(2)).toBe(3);
});

test("Tab expands the tab after an empty quote marker to its old columns", () => {
  const before = "- old\n- move\n  >\t";
  const edit = listTabEdit(before, 12, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(applyEdit(before, edit)).toBe("- old\n  - move\n    > ");
  expect(edit.map(12)).toBe(14);
});

for (const [key, before, after] of [
  [
    "Tab",
    "- z\n\n-|\t\n  <pre>\n  code\n  </pre>",
    "- z\n\n  - |\n    <pre>\n    code\n    </pre>",
  ],
  [
    "Shift+Tab",
    "- z\n- a\n\n  -|\t\n    <pre>\n    code\n    </pre>",
    "- z\n- a\n\n- |\n  <pre>\n  code\n  </pre>",
  ],
  ["Tab", "- z\n- a|\n  -", "- z\n  - a|\n    - "],
  ["Shift+Tab", "- z\n  - a|\n  -\t\n    -\t", "- z\n- a|\n  -\t\n    -\t"],
  ["Shift+Tab", "- z\n  - a|\n  -\n    >\t", "- z\n- a|\n  -\n    >\t"],
  ["Tab", "- z\n- a|\n  -\t\n    -\t\n  >\t", "- z\n  - a|\n    - \n      - \n    > "],
  ["Shift+Tab", "1. p\n   2.|\t", "1. p\n2. |"],
  [
    "Shift+Tab",
    "- z\n- a\n  - b|\n  -\t\n    -\t\n      1.\t",
    "- z\n- a\n- b|\n  -\t\n    -\t\n      1.\t",
  ],
  ["Shift+Tab", "- z\n  - - a|", "- z\n  -\n  - a|"],
  ["Tab", "- z\n- [ ]\tq|", "- z\n  - [ ]\tq|"],
  ["Tab", "- z\n-\t|", "- z\n  - |"],
  ["Tab", "1. z\n2.\t|", "1. z\n   1. |"],
  ["Tab", "- z\n- a|\n-\t", "- z\n  - a|\n-\t"],
  ["Tab", "- z\n- a|\n  >\t\t", "- z\n  - a|\n    >     "],
] as const) {
  test(`${key} writes only physically moved empty marker padding and keeps block data: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionStart, selectionEnd, value } = field;
    const edit = listTabEdit(value, selectionStart, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    expect(blockValues(field.value)).toEqual(blockValues(value));
  });
}

for (const [before, after] of [
  ["- z\n|- a|\n  - >\t-\tb", "- z\n  - |a|\n    - >   -   b"],
  ["- z\n|- a|\n   > > p\n   >\tq", "- z\n  - |a|\n     > > p\n     >    q"],
] as const) {
  test(`selected nested prefixes preserve their parser columns: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { value, selectionStart, selectionEnd } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, false);
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
  });
}

for (const [key, before, after, items, quoteWords] of [
  [
    "Tab",
    "- z\n-|\t- b",
    "- z\n  -   |- b",
    [
      ["z", null, 1, null],
      ["", "z", 2, null],
      ["b", "", 3, null],
    ],
    "",
  ],
  [
    "Shift+Tab",
    "- z\n  - a|\n    -\t-\tb",
    "- z\n- a|\n  -   -   b",
    [
      ["z", null, 1, null],
      ["a", null, 1, null],
      ["", "a", 2, null],
      ["b", "", 3, null],
    ],
    "",
  ],
  [
    "Tab",
    "- z\n- a|\n  > -\t> q",
    "- z\n  - a|\n    > -   > q",
    [
      ["z", null, 1, null],
      ["a", "z", 2, null],
      ["", "a", 3, null],
    ],
    "q",
  ],
  [
    "Tab",
    "- z\n- a|\n  - >\t-\tb",
    "- z\n  - a|\n    - >   -   b",
    [
      ["z", null, 1, null],
      ["a", "z", 2, null],
      ["", "a", 3, null],
      ["b", "", 4, null],
    ],
    "",
  ],
  [
    "Tab",
    "- z\n- a|\n    >\t> q",
    "- z\n  - a|\n      >   > q",
    [
      ["z", null, 1, null],
      ["a", "z", 2, null],
    ],
    "q",
  ],
  [
    "Tab",
    "- z\n|- a|\n  > -\t> q",
    "- z\n  - |a|\n    > -   > q",
    [
      ["z", null, 1, null],
      ["a", "z", 2, null],
      ["", "a", 3, null],
    ],
    "q",
  ],
  [
    "Tab",
    "- z\n-|\n  1.\t-\tkid",
    "- z\n  - |1.    -   kid",
    [
      ["z", null, 1, null],
      ["", "z", 2, null],
      ["", "", 3, null],
      ["kid", "", 4, null],
    ],
    "",
  ],
  [
    "Tab",
    "- z\n- a|\n  > p\n        >\tq",
    "- z\n  - a|\n    > p\n          >\tq",
    [
      ["z", null, 1, null],
      ["a", "z", 2, null],
    ],
    "p\n>\tq",
  ],
  [
    "Shift+Tab",
    "- z\n  - a|\n    > p\n          >\tq",
    "- z\n- a|\n  > p\n        >\tq",
    [
      ["z", null, 1, null],
      ["a", null, 1, null],
    ],
    "p\n>\tq",
  ],
  [
    "Tab",
    "- z\n- a|\n    > p\n          >\tq",
    "- z\n  - a|\n      > p\n            >\tq",
    [
      ["z", null, 1, null],
      ["a", "z", 2, null],
    ],
    "p\n>\tq",
  ],
  [
    "Tab",
    "- z\n- a|\n   > > p\n   >\tq",
    "- z\n  - a|\n     > > p\n     >    q",
    [
      ["z", null, 1, null],
      ["a", "z", 2, null],
    ],
    "p\nq",
  ],
] as const) {
  test(`${key} keeps containers and literal quote words through tab padding: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit =
      selectionStart === selectionEnd
        ? listTabEdit(value, selectionStart, key === "Shift+Tab")
        : listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
    if (quoteWords !== "") {
      expect(outline(field.value)).toContain(`quote[p:${JSON.stringify(quoteWords)}]`);
    }
  });
}

for (const [first, token, indent, kidIndent] of [
  ["-", "-", "  ", "    "],
  ["1.", "2.", "   ", "      "],
] as const) {
  for (const padding of ["\t", "  ", "   ", "    "]) {
    for (const key of ["Tab", "Shift+Tab"]) {
      test(`${key} keeps an empty ${token} item's words at its content column with ${JSON.stringify(padding)}`, () => {
        const before =
          key === "Tab"
            ? `${first} Parent\n\n${token}${padding}\n${indent}kid`
            : `${first} Parent\n\n${indent}${token}${padding}\n${kidIndent}kid`;
        const after =
          key === "Tab"
            ? `${first} Parent\n\n${indent}${token === "2." ? "1." : token} \n${kidIndent}kid`
            : `${first} Parent\n\n${token} \n${indent}kid`;
        const at = before.indexOf("\n\n") + 2 + (key === "Tab" ? 0 : indent.length);
        const edit = listTabEdit(before, at, key === "Shift+Tab");
        if (edit === undefined) throw new Error("The key was not taken");
        const moved = applyEdit(before, edit);
        expect(moved).toBe(after);
        expect(gfmItems(moved)).toEqual([
          ["Parent", null, 1, null],
          ["kid", key === "Tab" ? "Parent" : null, key === "Tab" ? 2 : 1, null],
        ]);
        expect(edit.map(before.indexOf("kid") + 1)).toBe(after.indexOf("kid") + 1);
      });
    }
  }
}

for (const [key, before, after, depth] of [
  ["Tab", ">\t>\t- z\n>\t>\t- b", ">\t>\t- z\n>   >     - b", 2],
  ["Tab", ">\t- z\n>\t- b", ">\t- z\n>     - b", 2],
  ["Shift+Tab", ">\t- z\n>\t  - b", ">\t- z\n>   - b", 1],
  ["Shift+Tab", ">\t- - b", ">\t-\n>   - b", 1],
  ["Tab", ">\t- b\n>\t- z", ">\t- b\n>\t- z", 1],
  ["Shift+Tab", ">\t- z\n>\t- b", ">\t- z\n>\t- b", 1],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} ${key} expands only a moved line's outer quote tabs: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("b");
      const to = from + 1;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from, key === "Shift+Tab")
          : listSelectionTabEdit(before, from, to, key === "Shift+Tab");
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe("b");
      expect(itemDepth(moved, "b")).toBe(depth);
    });
  }
}

for (const [key, before, after] of [
  ["Tab", "> - z\n> - b\n>\tmore", "> - z\n>   - b\n>     more"],
  ["Shift+Tab", "> - z\n>   - b\n>\t  more", "> - z\n> - b\n>   more"],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} ${key} expands the outer quote tab of a moved continuation: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("b");
      const to = from + 1;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from, key === "Shift+Tab")
          : listSelectionTabEdit(before, from, to, key === "Shift+Tab");
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual(
        key === "Tab"
          ? [
              ["z", null, 1, null],
              ["b\nmore", "z", 2, null],
            ]
          : [
              ["z", null, 1, null],
              ["b\nmore", null, 1, null],
            ]
      );
      expect(moved.slice(edit.map(from), edit.map(to))).toBe("b");
    });
  }
}

// A tab between a marker and its task's box is padding: Tab writes it as spaces of its width, so
// the task's content column, and the code under it, keep their place. The tab after the box is
// GFM's one separator before the task's words, past the padding, so it stays a tab and the task
// keeps its state and words. A caret at the start of `a` and a selection of it move it alike.
for (const [box, checked] of [
  ["[ ]", false],
  ["[x]", true],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Tab keeps ${box}'s tab separator when moving its marker's padding`, () => {
      const before = `- z\n- a\n  -\t${box}\tb\n\n\t\t    code`;
      const after = `- z\n  - a\n    - ${box}\tb\n\n              code`;
      const edit =
        mode === "caret"
          ? listTabEdit(before, 6, false)
          : listSelectionTabEdit(before, 6, 7, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual([
        ["z", null, 1, null],
        ["a", "z", 2, null],
        ["b", "a", 3, checked],
      ]);
      expect(codeValues(before)).toEqual(["    code"]);
      expect(codeValues(moved)).toEqual(["    code"]);
      expect(moved.slice(edit.map(6), edit.map(7))).toBe("a");
    });
  }
}

// A moved line outside code and HTML holds no content in its leading spaces and tabs: CommonMark
// reads only their columns. So Tab writes its whole indent as spaces at its old column plus the
// move, where a tab kept past the item's content column would reach the next tab stop: `code`
// would read as indented code, and `c` as more of b's words. A caret at the end of the item's
// words and a selection of them move it alike.
for (const [before, after, words, was, blocks] of [
  [
    "- a\n- b\n\n  \tcode",
    "- a\n  - b\n\n      code",
    "b",
    'list[item(p:"a"), item(p:"b", p:"code")]',
    'list[item(p:"a", list[item(p:"b", p:"code")])]',
  ],
  [
    "- a\n- b\n  \t- c",
    "- a\n  - b\n      - c",
    "b",
    'list[item(p:"a"), item(p:"b", list[item(p:"c")])]',
    'list[item(p:"a", list[item(p:"b", list[item(p:"c")])])]',
  ],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Tab writes the indent of a moved line outside code and HTML as spaces: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf(words);
      const to = from + words.length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, to, false)
          : listSelectionTabEdit(before, from, to, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(outline(before)).toBe(was);
      expect(outline(moved)).toBe(blocks);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe(words);
    });
  }
}

// Tab nests an item under an empty item whose marker only spaces or tabs follow at that item's
// content column (`contentIndent`), one column past the marker: two columns under `-`, three under
// `1.`, however many spaces or tabs follow the marker. After four spaces, a tab and a space, or a
// tab after `1.`, the end of the padding is further in, where GFM can read Charlie as code or as
// more of Alpha's words; after `  -\t` that end is the content column itself. The box reads the
// empty item under Alpha's words as the first item of Alpha's sublist (`emptyItemChain`), which
// stays where it is. A caret in Charlie's words and a selection from
// Alpha's words to Charlie's move Charlie alike, and GFM reads the result as `parent`'s words with
// Charlie in it: none, where Alpha's words read as a heading over the `-` line, or Alpha's words
// and the `1.` line, which read as more of them.
for (const [before, after, parent] of [
  ["- Alpha\n  -    \n  - Charlie", "- Alpha\n  -    \n    - Charlie", ""],
  ["- Alpha\n  -\t\n  - Charlie", "- Alpha\n  -\t\n    - Charlie", ""],
  ["- Alpha\n  -\t \n  - Charlie", "- Alpha\n  -\t \n    - Charlie", ""],
  ["1. Alpha\n   1.   \n   1. Charlie", "1. Alpha\n   1.   \n      1. Charlie", "Alpha\n1."],
  ["1. Alpha\n   1.\t\n   1. Charlie", "1. Alpha\n   1.\t\n      1. Charlie", "Alpha\n1."],
  ["1. Alpha\n   1.\t \n   1. Charlie", "1. Alpha\n   1.\t \n      1. Charlie", "Alpha\n1."],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Tab nests an item at a padded empty item's content column: ${JSON.stringify(before)}`, () => {
      const caret = before.indexOf("Charlie") + 3;
      const edit =
        mode === "caret"
          ? listTabEdit(before, caret, false)
          : listSelectionTabEdit(before, before.indexOf("Alpha"), caret, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(gfmItems(moved)).toEqual([
        [parent, null, 1, null],
        ["Charlie", parent, 2, null],
      ]);
    });
  }
}
