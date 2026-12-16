import { expect, test } from "bun:test";
import { maxBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown } from "mdast-util-from-markdown";

import {
  blockValues,
  blockWords,
  codeValues,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
  type MarkdownNode,
  paragraphWords,
} from "../../__tests__/markdown-list-items";
import {
  applyEdit,
  applyListKey,
  expectMarked,
  itemDepth,
  itemRuns,
  markedBox,
  standInExecCommand,
} from "./textarea-list-fixture";
import { textareaListKey, textareaListNewline } from "./textarea-list-keys";
import { changesNothing, joinEdits } from "./textarea-list-edits";
import { TABLES } from "./textarea-list-reading";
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

for (const [id, before, expected, values] of [
  [
    "QF-quoted-fence-tab",
    "- Parent\n- Item\n  > ```\n  > before\n  > \t\n  > after\n  > ```",
    "- Parent\n  - Item\n    > ```\n    > before\n    > \t\n    > after\n    > ```",
    ["before\n\t\nafter"],
  ],
  [
    "QH-quoted-html-tab",
    "- Parent\n- Item\n  > <pre>\n  > before\n  > \t\n  > after\n  > </pre>",
    "- Parent\n  - Item\n    > <pre>\n    > before\n    > \t\n    > after\n    > </pre>",
    ["<pre>\nbefore\n\t\nafter\n</pre>"],
  ],
] as const) {
  test(`${id}: Tab keeps a quoted code or HTML line of whitespace as written`, () => {
    const edit = listTabEdit(before, 15, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const after = applyEdit(before, edit);
    expect(after).toBe(expected);
    expect(edit.map(15)).toBe(17);
    expect(blockValues(after)).toEqual(values);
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

for (const [id, block, moved] of [
  ["B-fence", "  ```\n  x\n  ```", "    ```\n    x\n    ```"],
  ["B-quote", "  > q", "    > q"],
  ["B-indented", "      code", "        code"],
  ["B-heading", "  # h", "    # h"],
  ["B-html", "  <div>\n  x\n  </div>", "    <div>\n    x\n    </div>"],
  ["B-table", "  | a |\n  | - |\n  | b |", "    | a |\n    | - |\n    | b |"],
  ["B-break", "  ***", "    ***"],
  ["B-list2", "  2. kid", "    2. kid"],
] as const) {
  for (const blank of ["", "\n"]) {
    test(`${id}: Tab adds no blank line and keeps an existing one: ${JSON.stringify(blank)}`, () => {
      const before = `- z\n${blank}-\n${block}`;
      const caret = 5 + blank.length;
      const edit = listTabEdit(before, caret, false);
      if (edit === undefined) throw new Error("The key was not taken");
      expect(applyEdit(before, edit)).toBe(`- z\n${blank}  - \n${moved}`);
      expect(edit.map(caret)).toBe(8 + blank.length);
    });
  }
}

for (const [id, before, caret, after, placed] of [
  ["J-words", "- z\n-\n  more", 5, "- z\n  - more", 8],
  ["J-box", "- z\n- [ ]\n  more", 9, "- z\n  - [ ] more", 12],
  ["J-list", "- z\n-\n  - kid", 5, "- z\n  - - kid", 8],
] as const) {
  test(`${id}: an existing marker-line join remains available`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(placed);
  });
}

for (const [id, before, caret, after, placed] of [
  ["E-empty", "- z\n-", 5, "- z\n  - ", 8],
  ["C-chain", "- z\n- -", 4, "- z\n  - - ", 8],
  ["C-chain-quote", "- z\n- -\n    > q", 4, "- z\n  - - \n      > q", 8],
  [
    "C-chain-fence",
    "- z\n- -\n    ```\n    x\n    ```",
    4,
    "- z\n  - - \n      ```\n      x\n      ```",
    8,
  ],
] as const) {
  test(`${id}: the boxed chain bound depends only on the marker line`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(placed);
  });
}

for (const [id, before, caret] of [
  ["C-chain-inner", "- z\n- -", 7],
  ["C-chain-quote-inner", "- z\n- -\n    > q", 7],
  ["A1-1-inner", "- z\n-\t- b", 9],
] as const) {
  test(`${id}: Tab leaves the first inner item and its caret unchanged`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(changesNothing(edit)).toBe(true);
    expect(applyEdit(before, edit)).toBe(before);
    expect(edit.map(caret)).toBe(caret);
  });
}

for (const [id, before, caret, after, placed, items] of [
  [
    "K-tab-code",
    "- a\n\n      code\n- ",
    18,
    "- a\n\n      code\n- ",
    18,
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  [
    "K-tab-fence",
    "- a\n\n  ```\n  code\n  ```\n- ",
    26,
    "- a\n\n  ```\n  code\n  ```\n  - ",
    28,
    [
      ["a", null, 1, null],
      ["", "a", 2, null],
    ],
  ],
] as const) {
  test(`${id}: Tab reads an empty item through Dispatch's indented-code rule`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const written = applyEdit(before, edit);
    expect(written).toBe(after);
    expect(edit.map(caret)).toBe(placed);
    expect(gfmItems(written)).toEqual(items);
    expect(codeValues(written)).toEqual(["code"]);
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

for (const [before, after, outdent] of [
  ["- Parent\n  - Child\n- Target", "- Parent\n  - Child\n  - Target", false],
  ["9. Parent\n   1. Child\n10. Target", "9. Parent\n   1. Child\n   10. Target", false],
  ["10. Parent\n    1. Child\n11. Target", "10. Parent\n    1. Child\n    11. Target", false],
  [" - Parent\n- Target", " - Parent\n   - Target", false],
  ["-  Parent\n- Target", "-  Parent\n   - Target", false],
  ["10.  Parent\n11. Target", "10.  Parent\n     1. Target", false],
  [
    "- [ ] Parent\n  - [x] Child\n- [ ] Target",
    "- [ ] Parent\n  - [x] Child\n  - [ ] Target",
    false,
  ],
  [
    "- Parent\n- Target\n  continuation\n\n  - Descendant\n- Tail",
    "- Parent\n  - Target\n    continuation\n\n    - Descendant\n- Tail",
    false,
  ],
  [
    "10. Parent\n    - Target\n      - Descendant\n11. Tail",
    "10. Parent\n- Target\n  - Descendant\n11. Tail",
    true,
  ],
  [
    "- Parent\n  - Before\n  - Target\n    more\n- Tail",
    "- Parent\n  - Before\n- Target\n  more\n- Tail",
    true,
  ],
  ["- Parent\n- Target\n  - > -\tb", "- Parent\n  - Target\n    - > - b", false],
] as const) {
  test(`moves only the item subtree: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, outdent);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(after.indexOf("Target") + 3);
  });
}

// A line of only spaces or tabs inside fenced or indented code is a line of that code: its columns
// past the code's column are code. Tab and Shift+Tab move it as far as the code's other lines, in
// the moved item, in the items under it, in the later items Shift+Tab puts in the lifted item and
// in the parent's later blocks that Shift+Tab puts there, in a quote too, so the code keeps it.
// Each line whose indent is code, every line of indented code and each line of fenced code between
// its fences, keeps every byte past the code's own column, which CommonMark strips: four columns
// past the content column of the item that holds the code for indented code, a nested item's
// included, and the column of its opening fence for fenced code. A tab past that column stays a
// tab, a tab that column cuts through keeps its columns past it as spaces, and the columns before
// it are written as spaces at their new place. A fence line's indent is no code: the opening and
// the closing fence get their whole indent written as spaces, so the closing fence still closes;
// a last line that looks like a fence but stands four or more columns in is code of an unclosed
// fence and keeps its bytes.
// An empty line, and a line of only spaces or tabs outside code, is a blank line and stays as it
// is. On a moved line, the columns after each marker and each quote's `>`, up to the next of them
// or to where the content of the line's block starts, are written as spaces of their old width:
// at a new column a tab there would reach another tab stop, move the content against its marker
// or quote, and change the code under it or make Tab refuse. In code and HTML that content starts
// at the block's column, so a tab that column cuts through keeps its columns past it as spaces
// and a whole tab past it stays a tab; elsewhere it starts at the line's words. A line that only
// looks like a marker inside code keeps its bytes. A caret at the end of the item's words and a
// selection of them move it alike, one level in for Tab and one level out for Shift+Tab.
for (const [key, before, after, words, code] of [
  [
    "Shift+Tab",
    "1. Step\n   - sub\n\n   ```py\n   def f():\n       x = 1\n       \n       return x\n   ```",
    "1. Step\n- sub\n\n  ```py\n  def f():\n      x = 1\n      \n      return x\n  ```",
    "sub",
    "def f():\n    x = 1\n    \n    return x",
  ],
  [
    "Shift+Tab",
    "10. Alpha\n    - Bravo\n\n    ```\n    x\n        \n    ```",
    "10. Alpha\n- Bravo\n\n  ```\n  x\n      \n  ```",
    "Bravo",
    "x\n    ",
  ],
  [
    "Tab",
    "- a\n- b\n\n  ```\n  x\n      \n  ```",
    "- a\n  - b\n\n    ```\n    x\n        \n    ```",
    "b",
    "x\n    ",
  ],
  [
    "Tab",
    "- a\n- b\n\n  ```\n  x\n\t\n  ```",
    "- a\n  - b\n\n    ```\n    x\n      \n    ```",
    "b",
    "x\n  ",
  ],
  [
    "Shift+Tab",
    "- Alpha\n  - Bravo\n\n        x\n          \n        y",
    "- Alpha\n- Bravo\n\n      x\n        \n      y",
    "Bravo",
    "x\n  \ny",
  ],
  [
    "Shift+Tab",
    "> 10. Alpha\n>     - Bravo\n>\n>     ```\n>     x\n>         \n>     ```",
    "> 10. Alpha\n> - Bravo\n>\n>   ```\n>   x\n>       \n>   ```",
    "Bravo",
    "x\n    ",
  ],
  [
    "Tab",
    "- a\n- b\n     \t\n  more\n\n  ```\n  x\n      \n  ```",
    "- a\n  - b\n     \t\n    more\n\n    ```\n    x\n        \n    ```",
    "b",
    "x\n    ",
  ],
  [
    "Shift+Tab",
    "- Alpha\n  1. Bravo\n     \t\n     more\n\n  para\n  \t \n  ```\n  x\n      \n  ```",
    "- Alpha\n1. Bravo\n     \t\n   more\n\n   para\n  \t \n   ```\n   x\n       \n   ```",
    "Bravo",
    "x\n    ",
  ],
  [
    "Tab",
    "- a\n- b\n\n  ```\n  x\n  \t\n  ```",
    "- a\n  - b\n\n    ```\n    x\n    \t\n    ```",
    "b",
    "x\n\t",
  ],
  ["Tab", "- a\n- b\n\n  ```\n  \tx\n  ```", "- a\n  - b\n\n    ```\n    \tx\n    ```", "b", "\tx"],
  ["Tab", "- a\n- b\n\n      \tx", "- a\n  - b\n\n        \tx", "b", "\tx"],
  [
    "Tab",
    "- a\n- b\n\n      \tcode\n      more",
    "- a\n  - b\n\n        \tcode\n        more",
    "b",
    "\tcode\nmore",
  ],
  ["Shift+Tab", "- a\n  - b\n\n    \tcode", "- a\n- b\n\n      code", "b", "code"],
  ["Tab", "- a\n- b\n\n  \t  code", "- a\n  - b\n\n        code", "b", "code"],
  [
    "Shift+Tab",
    "- a\n  - b\n\n        code\n    \t  more",
    "- a\n- b\n\n      code\n        more",
    "b",
    "code\n  more",
  ],
  ["Tab", "- a\n- b\n\n\t  \tcode", "- a\n  - b\n\n        \tcode", "b", "\tcode"],
  ["Tab", "- a\n- b\n\n\t\t  code", "- a\n  - b\n\n            code", "b", "    code"],
  [
    "Tab",
    "- a\n- b\n\n   ```\n  \t  x\n   \ty\n   ```",
    "- a\n  - b\n\n     ```\n        x\n     \ty\n     ```",
    "b",
    "   x\n\ty",
  ],
  ["Tab", "- a\n- b\n\n  ```\n  x\n  \t```", "- a\n  - b\n\n    ```\n    x\n      ```", "b", "x"],
  [
    "Tab",
    "- a\n- b\n\n  ```\n  x\n  \t  ```",
    "- a\n  - b\n\n    ```\n    x\n    \t  ```",
    "b",
    "x\n\t  ```",
  ],
  [
    "Tab",
    "- a\n- b\n  - c\n\n    \t  code\n        \tz",
    "- a\n  - b\n    - c\n\n            code\n          \tz",
    "b",
    "  code\n\tz",
  ],
  [
    "Tab",
    "- a\n- b\n  - c\n    ```\n  \tx\n    ```",
    "- a\n  - b\n    - c\n      ```\n      x\n      ```",
    "b",
    "x",
  ],
  [
    "Shift+Tab",
    "- a\n  - b\n    - c\n      ```\n     \tx\n      ```",
    "- a\n- b\n  - c\n    ```\n      x\n    ```",
    "b",
    "  x",
  ],
  ["Tab", "- a\n- b\n  ```\n  x\n  y\n- c", "- a\n  - b\n    ```\n    x\n    y\n- c", "b", "x\ny"],
  ["Shift+Tab", "- a\n  - b\n    ```\n    x\n- c", "- a\n- b\n  ```\n  x\n- c", "b", "x"],
  ["Tab", "- a\n- b\n  ~~~\n  x\n  y\n- c", "- a\n  - b\n    ~~~\n    x\n    y\n- c", "b", "x\ny"],
  ["Shift+Tab", "- a\n  - b\n    ~~~\n    x\n- c", "- a\n- b\n  ~~~\n  x\n- c", "b", "x"],
  ["Tab", "- a\n- b\n  ```\n  x\n    ", "- a\n  - b\n    ```\n    x\n      ", "b", "x\n  "],
  ["Tab", "- a\n- b\n  ```\n  x\n  - c", "- a\n  - b\n    ```\n    x\n    - c", "b", "x\n- c"],
  [
    "Tab",
    "- a\n- b\n  - c\n\n    ```\n    \tx\n    ```",
    "- a\n  - b\n    - c\n\n      ```\n      \tx\n      ```",
    "b",
    "\tx",
  ],
  [
    "Tab",
    "1. a\n2. b\n\n   ```\n   \tx\n   ```",
    "1. a\n   1. b\n\n      ```\n      \tx\n      ```",
    "b",
    "\tx",
  ],
  [
    "Tab",
    "> - a\n> - b\n>\n>   ```\n>   x\n>   \t\n>   ```",
    "> - a\n>   - b\n>\n>     ```\n>     x\n>     \t\n>     ```",
    "b",
    "x\n\t",
  ],
  [
    "Shift+Tab",
    "1. Alpha\n   - Bravo\n   - Charlie\n\n     ```\n     x\n     \t\n     ```",
    "1. Alpha\n- Bravo\n  - Charlie\n\n    ```\n    x\n    \t\n    ```",
    "Bravo",
    "x\n\t",
  ],
  [
    "Shift+Tab",
    "- Alpha\n  1. Bravo\n\n  ```\n  \tx\n  ```",
    "- Alpha\n1. Bravo\n\n   ```\n   \tx\n   ```",
    "Bravo",
    "\tx",
  ],
  [
    "Tab",
    "- z\n- a\n  - -\tb\n\n\t\t    code",
    "- z\n  - a\n    - -   b\n\n              code",
    "a",
    "code",
  ],
  [
    "Tab",
    "- z\n- a\n  - -\tb\n\t\t   ```\n\t\t   x\n\t\t   ```",
    "- z\n  - a\n    - -   b\n             ```\n             x\n             ```",
    "a",
    "x",
  ],
  ["Tab", "- z\n-\ta\n\n\t\tcode", "- z\n  -   a\n\n          code", "a", "code"],
  [
    "Shift+Tab",
    "- z\n  - a\n    - -\tb\n\n\t\t    code",
    "- z\n- a\n  - - b\n\n          code",
    "a",
    "code",
  ],
  [
    "Tab",
    "> - z\n> - a\n>   - -\tb\n>\n> \t\t    code",
    "> - z\n>   - a\n>     - - b\n>\n>             code",
    "a",
    "code",
  ],
  ["Tab", "-   z\n- a\n  - -\t\tcode", "-   z\n    - a\n      - -       code", "a", "  code"],
  [
    "Tab",
    "- z\n- a\n  ```\n  -\tliteral\n  ```",
    "- z\n  - a\n    ```\n    -\tliteral\n    ```",
    "a",
    "-\tliteral",
  ],
  ["Tab", "- z\n- a\n  -\t    code", "- z\n  - a\n    -     code", "a", "code"],
  ["Tab", "- z\n- a\n  -\t    ```", "- z\n  - a\n    -     ```", "a", "```"],
  [
    "Tab",
    "9. z\n10. a\n    - -\tb\n\n\t\t    code",
    "9. z\n   1. a\n      - - b\n\n              code",
    "a",
    "code",
  ],
  ["Tab", "- z\n- a\n  -\t\tcode", "- z\n  - a\n    -     code", "a", "code"],
  ["Tab", "- z\n- a\n  -\t\t\tcode", "- z\n  - a\n    -     \tcode", "a", "\tcode"],
  ["Tab", "- z\n- a\n  - \t  code", "- z\n  - a\n    -       code", "a", "  code"],
  ["Tab", "- z\n- a\n  -\t    \tcode", "- z\n  - a\n    -     \tcode", "a", "\tcode"],
  ["Tab", "- z\n- a\n  >\t    code", "- z\n  - a\n    >     code", "a", "code"],
  [
    "Tab",
    "- z\n- a\n  > ```\n  > x\n  >\t\n  > y\n  > ```",
    "- z\n  - a\n    > ```\n    > x\n    > \n    > y\n    > ```",
    "a",
    "x\n\ny",
  ],
  [
    "Tab",
    "- z\n- a\n  > -\tb\n  >\n  >         code",
    "- z\n  - a\n    > -   b\n    >\n    >         code",
    "a",
    "code",
  ],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} ${key} moves each line of code with the code that holds it: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf(words);
      const to = from + words.length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, to, key === "Shift+Tab")
          : listSelectionTabEdit(before, from, to, key === "Shift+Tab");
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(itemDepth(moved, words)).toBe(itemDepth(before, words) + (key === "Tab" ? 1 : -1));
      expect(codeValues(before)).toEqual([code]);
      expect(codeValues(moved)).toEqual([code]);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe(words);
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

// The column of fenced code is counted from where its fence line's quotes end, past the markers of
// the items that open on that line before the quote (`sourceLine`): in `- > - - ```js` the
// quote ends at column 4 and the fence stands at column 8, so the code's column is four columns
// past the quote. A selection from the inner item's marker lifts that item beside the item before
// it. On the code's line the four columns before that column become two spaces and the tab after
// them stays, so the code keeps `\tx`; the closing fence gets its whole indent written as spaces.
test("selection Shift+Tab reads a fence's column past the markers before its line's quote", () => {
  const before = "- > - - ```js\n  >     \tx\n  >     ```\n- Delta";
  const edit = listSelectionTabEdit(before, before.indexOf("- ```"), before.indexOf("\n"), true);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(before, edit);
  expect(moved).toBe("- > -\n  > - ```js\n  >   \tx\n  >   ```\n- Delta");
  expect(codeValues(before)).toEqual(["\tx"]);
  expect(codeValues(moved)).toEqual(["\tx"]);
  expect(gfmItems(before)).toEqual([
    ["", null, 1, null],
    ["", "", 2, null],
    ["", "", 3, null],
    ["Delta", null, 1, null],
  ]);
  expect(gfmItems(moved)).toEqual([
    ["", null, 1, null],
    ["", "", 2, null],
    ["", "", 2, null],
    ["Delta", null, 1, null],
  ]);
});

// A line of only spaces or tabs inside an HTML block that a blank line does not end, a `<pre>`,
// `<script>`, `<style>` or `<textarea>`, a comment, a processing instruction, a declaration or
// CDATA, is a line of that block, as in code: its columns past the block's column are HTML. Tab
// and Shift+Tab move it as far as the block's other lines, in the moved item, in the items under
// it and in the later items Shift+Tab puts in the lifted item, in a quote too, so the block keeps
// it. HTML strips nothing past the content column of the item that holds it, so each line after
// the block's first keeps every byte past that column, a tab there included. Such a line ends any
// other HTML block, as a `<div>`: there it is a blank line and stays as it is. A tab after the
// marker of an item that holds the block is written as spaces of its width, so the block keeps
// its column in that item, and a line that only looks like a marker inside the block keeps its
// bytes. A caret at the end of the item's words and a selection of them move it alike.
for (const [key, before, after, words, html] of [
  [
    "Tab",
    "- a\n- b\n\n  <pre>\n  x\n      \n  </pre>",
    "- a\n  - b\n\n    <pre>\n    x\n        \n    </pre>",
    "b",
    "<pre>\nx\n    \n</pre>",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <script>\n  x\n      \n  </script>",
    "- a\n  - b\n\n    <script>\n    x\n        \n    </script>",
    "b",
    "<script>\nx\n    \n</script>",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <style>\n  x\n      \n  </style>",
    "- a\n  - b\n\n    <style>\n    x\n        \n    </style>",
    "b",
    "<style>\nx\n    \n</style>",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <textarea>\n  x\n      \n  </textarea>",
    "- a\n  - b\n\n    <textarea>\n    x\n        \n    </textarea>",
    "b",
    "<textarea>\nx\n    \n</textarea>",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <!--\n  x\n      \n  -->",
    "- a\n  - b\n\n    <!--\n    x\n        \n    -->",
    "b",
    "<!--\nx\n    \n-->",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <?php\n  x\n      \n  ?>",
    "- a\n  - b\n\n    <?php\n    x\n        \n    ?>",
    "b",
    "<?php\nx\n    \n?>",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <!DOCTYPE html\n  x\n      \n  >",
    "- a\n  - b\n\n    <!DOCTYPE html\n    x\n        \n    >",
    "b",
    "<!DOCTYPE html\nx\n    \n>",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <![CDATA[\n  x\n      \n  ]]>",
    "- a\n  - b\n\n    <![CDATA[\n    x\n        \n    ]]>",
    "b",
    "<![CDATA[\nx\n    \n]]>",
  ],
  [
    "Tab",
    "> - a\n> - b\n>\n>   <!--\n>   x\n>       \n>   -->",
    "> - a\n>   - b\n>\n>     <!--\n>     x\n>         \n>     -->",
    "b",
    "<!--\nx\n    \n-->",
  ],
  [
    "Shift+Tab",
    "1. Alpha\n   - Bravo\n   - Charlie\n\n     <pre>\n     x\n         \n     </pre>",
    "1. Alpha\n- Bravo\n  - Charlie\n\n    <pre>\n    x\n        \n    </pre>",
    "Bravo",
    "<pre>\nx\n    \n</pre>",
  ],
  [
    "Tab",
    "- a\n- b\n  - c\n\n    <pre>\n  \t\tx\n    </pre>",
    "- a\n  - b\n    - c\n\n      <pre>\n      \tx\n      </pre>",
    "b",
    "<pre>\n\tx\n</pre>",
  ],
  [
    "Tab",
    "- a\n- b\n\n  <div>\n  x\n      \n  y",
    "- a\n  - b\n\n    <div>\n    x\n      \n    y",
    "b",
    "<div>\nx",
  ],
  [
    "Tab",
    "- z\n- a\n  - -\tb\n\n\t\t<pre>\n\t\t\tx\n\t\t</pre>",
    "- z\n  - a\n    - -   b\n\n          <pre>\n          \tx\n          </pre>",
    "a",
    "<pre>\n\tx\n</pre>",
  ],
  [
    "Tab",
    "- z\n- a\n  - -\tb\n\n\t\t<div>\n\t\tx\n\t\t</div>",
    "- z\n  - a\n    - -   b\n\n          <div>\n          x\n          </div>",
    "a",
    "<div>\nx\n</div>",
  ],
  [
    "Tab",
    "- z\n- a\n  <pre>\n  -\tliteral\n  </pre>",
    "- z\n  - a\n    <pre>\n    -\tliteral\n    </pre>",
    "a",
    "<pre>\n-\tliteral\n</pre>",
  ],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} ${key} moves a line of only spaces or tabs as its HTML block reads it: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf(words);
      const to = from + words.length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, to, key === "Shift+Tab")
          : listSelectionTabEdit(before, from, to, key === "Shift+Tab");
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(itemDepth(moved, words)).toBe(itemDepth(before, words) + (key === "Tab" ? 1 : -1));
      expect(blockValues(before)).toEqual([html]);
      expect(blockValues(moved)).toEqual([html]);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe(words);
    });
  }
}

for (const [key, before, after, words, html, [id, caret, placed]] of [
  [
    "Shift+Tab",
    "- z\n  - a\n    >\t<pre>\n    >\tx\n    >\t</pre>",
    "- z\n- a\n  >   <pre>\n  >   x\n  >   </pre>",
    "a",
    "  <pre>\n  x\n  </pre>",
    ["H-quote-tab-pre", 8, 6],
  ],
  [
    "Shift+Tab",
    "- z\n  - a\n    >\t<div>\n    >\tx\n    >\t</div>",
    "- z\n- a\n  >   <div>\n  >   x\n  >   </div>",
    "a",
    "  <div>\n  x\n  </div>",
    ["H-quote-tab-div", 8, 6],
  ],
  [
    "Shift+Tab",
    "- z\n  - a\n\n    >\t<pre>\n    >\tx\n    >\t</pre>",
    "- z\n- a\n\n  >   <pre>\n  >   x\n  >   </pre>",
    "a",
    "  <pre>\n  x\n  </pre>",
    ["H-quote-tab-blank", 8, 6],
  ],
  [
    "Shift+Tab",
    "- z\n  - a\n    >\tb\n    >\n    >\t<pre>\n    >\tx\n    >\t</pre>",
    "- z\n- a\n  >   b\n  >\n  >   <pre>\n  >   x\n  >   </pre>",
    "a",
    "  <pre>\n  x\n  </pre>",
    ["H-quote-tab-words", 8, 6],
  ],
  [
    "Shift+Tab",
    "- z\n  - a\n\n    >\t\n    >\t<pre>\n    >\tx\n    >\t</pre>",
    "- z\n- a\n\n  >   \n  >   <pre>\n  >   x\n  >   </pre>",
    "a",
    "  <pre>\n  x\n  </pre>",
    ["H-quote-tab-empty", 8, 6],
  ],
  [
    "Tab",
    "- z\n- a\n  >\t<pre>\n  >\tx\n  >\t</pre>",
    "- z\n  - a\n    > <pre>\n    > x\n    > </pre>",
    "a",
    "<pre>\nx\n</pre>",
    ["H-quote-tab-tab-control", 6, 8],
  ],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${id}: ${mode} ${key} keeps the HTML in the moved item's quote: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf(words);
      const to = from + words.length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, caret, key === "Shift+Tab")
          : listSelectionTabEdit(before, from, to, key === "Shift+Tab");
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      expect(itemDepth(moved, words)).toBe(itemDepth(before, words) + (key === "Tab" ? 1 : -1));
      expect(blockValues(before)).toEqual([html]);
      expect(blockValues(moved)).toEqual([html]);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe(words);
      expect(edit.map(caret)).toBe(placed);
      expect(gfmItems(moved)).toEqual(
        key === "Tab"
          ? [
              ["z", null, 1, null],
              ["a", "z", 2, null],
            ]
          : [
              ["z", null, 1, null],
              ["a", null, 1, null],
            ]
      );
      const owner = firstItem(gfmTree(moved), (item) => itemWords(item) === "a");
      expect(blockWords(owner)).toEqual(["a", "blockquote"]);
      const quote = owner?.children?.[1];
      expect(quote?.type).toBe("blockquote");
      expect(quote?.children?.filter((block) => block.type === "html")).toMatchObject([
        { type: "html", value: html },
      ]);
    });
  }
}

// An HTML block's opening indent is columns, not content bytes. Tab writes its tab as two spaces
// past b's new content column, still two columns wide, and the block stays HTML. The read-back
// compares that indent by columns and every other byte of the block exactly.
for (const mode of ["caret", "selection"] as const) {
  test(`${mode} Tab keeps the width of an HTML block's opening indent`, () => {
    const before = "- a\n- b\n  \t<pre>\n  x\n  </pre>";
    const after = "- a\n  - b\n      <pre>\n    x\n    </pre>";
    const from = before.indexOf("b");
    const to = from + 1;
    const edit =
      mode === "caret"
        ? listTabEdit(before, to, false)
        : listSelectionTabEdit(before, from, to, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(outline(moved)).toBe('list[item(p:"a", list[item(p:"b", html)])]');
    expect(blockValues(before)).toEqual(["\t<pre>\nx\n</pre>"]);
    expect(blockValues(moved)).toEqual(["  <pre>\nx\n</pre>"]);
    expect(moved.slice(edit.map(from), edit.map(to))).toBe("b");
  });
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

test("indent preserves the selected text through a following sibling", () => {
  const before = "- Before\n- Target\n- Tail";
  const edit = listTabEdit(before, 14, false);
  expect(edit).toBeDefined();
  if (edit === undefined) throw new Error("No list edit");
  const after = applyEdit(before, edit);
  const selection = [edit.map(14), edit.map(22)] as const;
  expect(after).toBe("- Before\n  - Target\n- Tail");
  expect(selection).toEqual([16, 24]);
  expect(after.slice(...selection)).toBe("get\n- Ta");
});

for (const continuation of ["continuation", " continuation"]) {
  test(`outdent keeps continuation text: ${JSON.stringify(continuation)}`, () => {
    const before = `- Parent\n  - Target\n${continuation}\n- Tail`;
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, true);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    const after = applyEdit(before, edit);
    const continuationStart = before.indexOf("continuation");
    const selection = [
      edit.map(continuationStart + 3),
      edit.map(before.indexOf("Tail") + 2),
    ] as const;
    expect(after).toBe("- Parent\n- Target\ncontinuation\n- Tail");
    expect(edit.map(caret)).toBe(14);
    expect(edit.map(continuationStart)).toBe(18);
    expect(selection).toEqual([21, 35]);
    expect(after.slice(...selection)).toBe("tinuation\n- Ta");
  });
}

for (const text of [
  "```md\n- Before\n- Target\n```",
  "    - Before\n    - Target",
  "Before\n\nTarget\n---",
  "Plain Target line",
]) {
  test(`keeps native Tab outside a list: ${JSON.stringify(text)}`, () => {
    expect(listTabEdit(text, text.indexOf("Target") + 3, false)).toBeUndefined();
  });
}

test("top-level outdent leaves the list marker intact", () => {
  expect(listTabEdit("- Before\n- Target", 14, true)?.replacement).toBe("");
});

for (const text of [
  "- Target\n- Next",
  "- Parent\n  - Target\n- Next",
  "- Before\n\nA paragraph\n\n- Target",
]) {
  test(`consumes Tab on a first sibling without an edit: ${JSON.stringify(text)}`, () => {
    const edit = listTabEdit(text, text.indexOf("Target") + 3, false);
    expect(edit?.replacement).toBe("");
    expect(edit?.map(3)).toBe(3);
  });
}

for (const state of ["readOnly", "disabled", "held", "composing", "keyCode229"] as const) {
  test(`leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(field.value.length, field.value.length);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      cancelable: true,
      isComposing: state === "composing",
      key: "Tab",
      keyCode: state === "keyCode229" ? 229 : 9,
    });
    expect(textareaListKey(event, field)).toBe(false);
    expect(event.defaultPrevented).toBe(false);
    expect(field.value).toBe("- Before\n- Target");
  });
}

// Tab nests the item one level, in the Markdown CommonMark reads. An ordered list interrupts a
// paragraph only when it starts at 1, so a numbered item indented under a sibling with no sublist
// yet must open a list that can, or its line becomes more of the sibling's paragraph and the item
// is gone. A list in a quote is a list too, and a tab after a marker reaches the next tab stop.
for (const before of [
  "1. Before\n2. Target\n3. After",
  "9. Before\n10. Target\n11. After",
  "1) Before\n2) Target",
  "1. Before\n\n   more\n2. Target",
  "> - Before\n> - Target",
  "-\tBefore\n-\tTarget",
]) {
  test(`Tab nests the item under its previous sibling: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, "Target")).toBe(1);
    const after = applyListKey(before, before.indexOf("Target") + 3, false);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", "Target")).toBe(2);
    expect(itemDepth(after ?? "", "Before")).toBe(1);
  });
}

// Tab indents a new empty item, Shift+Tab then outdents it rather than moving the focus, and
// the text typed next lands in the item at the level the keys left it.
for (const [parent, marker] of [
  ["- Parent", "- "],
  ["1. Parent", "2. "],
] as const) {
  test(`a new empty item takes Tab and then Shift+Tab: ${JSON.stringify(marker)}`, () => {
    const empty = `${parent}\n${marker}`;
    const indented = applyListKey(empty, empty.length, false);
    expect(indented).toBeDefined();
    if (indented === undefined) return;
    expect(itemDepth(`${indented}Typed`, "Typed")).toBe(2);
    const outdented = applyListKey(indented, indented.length, true);
    expect(outdented).toBeDefined();
    expect(itemDepth(`${outdented ?? ""}Typed`, "Typed")).toBe(1);
  });
}

// A bare marker, with no space after it, nested on the line after its parent's words is no list
// item to CommonMark: `-` underlines the parent's words as a heading, and `*` or `1.` is more of
// them. Tab nests a bare marker, and Shift+Tab still finds a nested one, so the focus stays in the
// box, and outdents it. Either key writes the space after the bare marker that words typed into
// the item need, as the newline key does. An outdent keeps the item's number, as it does for a
// marker with a space, and `1.` after `1.` is the next item of the same list.
for (const [before, nested, outdented] of [
  ["- Parent\n-", "- Parent\n  -", "- Parent\n- "],
  ["* Parent\n*", "* Parent\n  *", "* Parent\n* "],
  ["1. Parent\n2.", "1. Parent\n   1.", "1. Parent\n1. "],
] as const) {
  test(`Tab nests a bare marker and Shift+Tab outdents it: ${JSON.stringify(before)}`, () => {
    expect(applyListKey(before, before.length, false)).toBe(`${nested} `);
    const after = applyListKey(nested, nested.length, true);
    expect(after).toBe(outdented);
    expect(itemDepth(after ?? "", "Parent")).toBe(1);
    expect(itemDepth(after ?? "", "")).toBe(1);
  });
}

// Where Tab or Shift+Tab moves an item and leaves the caret, or an end of a selection, at the one
// place of an empty item whose marker has nothing after it, past the bare marker, it writes the
// space after that marker, and the caret goes past it, where the newline key leaves it, so `Zed`
// typed there is the item's words, an item, where after the bare marker it would make `*Zed`, no
// marker. The box reads the parent's own marker alone under its words as the empty item Tab
// writes there, where CommonMark and the editor read it as more of those words: the key moves that
// item, in a bullet, a `+` and a numbered list alike, for a caret at the line's start and the end
// of a selection there. Where that item is the first of its list, Tab moves nothing and writes
// nothing (`that moves nothing keeps the text and the selection`, below). The same holds after a
// task's box, `[ ]` or `[x]`, that ends the empty task's line with no space after it: the key
// writes the space after the box, so `Zed` typed there is the task's words, a task, where right
// after the box it would make `[x]Zed`, no task, for a caret anywhere on that line and a
// selection over it, on Shift+Tab and on Tab. `|` marks the caret, or the selection's ends, before
// and after the key; `typed` is GFM's reading with `Zed` put in at the caret, or at the
// selection's end.
for (const [key, before, after, typed] of [
  [
    "Shift+Tab",
    "* Alpha\n|  *\n* Charlie",
    "* Alpha\n* |\n* Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "+ Alpha\n|  +\n+ Charlie",
    "+ Alpha\n+ |\n+ Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Alpha\n|   1.\n2. Charlie",
    "1. Alpha\n1. |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "* Al|pha\n|  *\n* Charlie",
    "* Al|pha\n* |\n* Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "* Zero\n* Al|pha\n|  *\n* Charlie",
    "* Zero\n  * Al|pha\n    * |\n* Charlie",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["Zed", "Alpha", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "+ Al|pha\n|  +\n+ Charlie",
    "+ Al|pha\n+ |\n+ Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Al|pha\n|   1.\n2. Charlie",
    "1. Al|pha\n1. |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Zero\n  - [x]|\n\n    more\n- [ ] Bravo",
    "- [ ] Zero\n- [x] |\n\n  more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", null, 1, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Zero\n|  - [x]\n\n    more\n- [ ] Bravo",
    "- [ ] Zero\n- [x] |\n\n  more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", null, 1, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Zero\n|  - [x]|\n\n    more\n- [ ] Bravo",
    "- [ ] Zero\n- [x] |\n\n  more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", null, 1, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n- [x]|\n\n  more\n- [ ] Bravo",
    "- [ ] Zero\n  - [x] |\n\n    more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", "Zero", 2, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n|- [x]|\n\n  more\n- [ ] Bravo",
    "- [ ] Zero\n  - [x] |\n\n    more\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Zed", "Zero", 2, true],
      ["Bravo", null, 1, false],
    ],
  ],
] as const) {
  test(`${key} writes the space after a bare marker or a task's box it leaves the caret past: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    const end = field.selectionEnd;
    expect(gfmItems(`${field.value.slice(0, end)}Zed${field.value.slice(end)}`)).toEqual(typed);
  });
}

// A caret or selection end in an empty non-task item's padding stands one space past its marker.
for (const [key, before, after] of [
  ["Tab", "- Alpha\n-   | ", "- Alpha\n  - |"],
  ["Tab", "- Alpha\n-\t | ", "- Alpha\n  - |"],
  ["Tab", "1. Alpha\n2.  | ", "1. Alpha\n   1. |"],
  ["Tab", "- Zero\n- Al|pha\n-  |  ", "- Zero\n  - Al|pha\n  - |"],
  ["Tab", "- Alpha\n-  |  \n- Bra|vo", "- Alpha\n  - |\n  - Bra|vo"],
  ["Shift+Tab", "- Alpha\n  -  |  \n  - Bra|vo", "- Alpha\n- |\n- Bra|vo"],
  ["Shift+Tab", "- Al|pha\n  -  |  \n  - Charlie", "- Al|pha\n- |\n  - Charlie"],
  ["Shift+Tab", "- Alpha\n  -\t | ", "- Alpha\n- |"],
] as const) {
  test(`${key} puts a caret or selection end after the first character of an empty item's padding: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
  });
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

// A line of markers alone directly under an item's words reads as empty items in the box,
// whichever markers it holds: a single `+`, `*`, `1.`, `1)` or `2.` as well as the parent's
// marker. Tab on the first item of that sublist changes nothing; Shift+Tab lifts it beside its
// parent. An item under such an empty item stands in it, so Shift+Tab lifts it beside that empty
// item, one level, where GFM reads the line of one `-` as the underline of the words above. A
// marker with words that cannot interrupt a paragraph, such as `2. Bravo`, still reads as the
// parent's words, and the keys move that parent. GFM reads a marker-only line as words until the
// key lifts it, where it reads as an item. `|` marks the caret before and after the key.
for (const [key, before, after, items] of [
  [
    "Shift+Tab",
    "- Alpha\n  +|\n- Charlie",
    "- Alpha\n+ |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n  +|\n- Charlie",
    "- Zulu\n- Alpha\n  +|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha\n+", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zulu\n- Alpha\n  +|\n- Charlie",
    "- Zulu\n- Alpha\n+ |\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  *|\n- Charlie",
    "- Alpha\n* |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  1.|\n- Charlie",
    "- Alpha\n1. |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n  2.|\n- Charlie",
    "- Zulu\n- Alpha\n  2.|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha\n2.", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n  2. Bravo|\n- Charlie",
    "- Zulu\n  - Alpha\n    2. Bravo|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha\n2. Bravo", "Zulu", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Alpha\n   1)|\n2. Charlie",
    "1. Alpha\n1) |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Alpha\n   +|\n2. Charlie",
    "1. Alpha\n+ |\n2. Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- [ ] Alpha\n  +|\n- [x] Charlie",
    "- [ ] Alpha\n+ |\n- [x] Charlie",
    [
      ["Alpha", null, 1, false],
      ["", null, 1, null],
      ["Charlie", null, 1, true],
    ],
  ],
  [
    "Shift+Tab",
    "> - Alpha\n>   +|\n> - Charlie",
    "> - Alpha\n> + |\n> - Charlie",
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  - Bravo\n    +|\n- Charlie",
    "- Alpha\n  - Bravo\n  + |\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Bravo", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- - Alpha\n    +|\n- Charlie",
    "- - Alpha\n  + |\n- Charlie",
    [
      ["", null, 1, null],
      ["Alpha", "", 2, null],
      ["", "", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zulu\n- Alpha\n\n  Para\n  +|\n- Charlie",
    "- Zulu\n- Alpha\n\n  Para\n  +|\n- Charlie",
    [
      ["Zulu", null, 1, null],
      ["Alpha", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Alpha\n  -\n    - Bravo|",
    "- Alpha\n  -\n  - Bravo|",
    [
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
] as const) {
  test(`${key} reads a marker-only line as empty items and a marker with words as words: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const caret = field.selectionStart;
    const edit = listTabEdit(field.value, caret, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

// A caret on any line of an item's words after their first stands in those words, as the editor's
// caret does, whether the line is indented under the item or lazy at column 0: Tab and Shift+Tab
// move that item as a caret on its marker line does, with its later lines, its later paragraph
// and its sublist, in a numbered list, which opens its sublist at 1, a task list, a quote, a
// sublist and inside markers that share a line, where the item is the inner one: the first of its
// list, which Tab leaves where it is and Shift+Tab lifts. The caret stays where the person put
// it, moved only with the text the key changes. The editor stores the first row as `* Zero\n  *
// Alpha more\n* Bravo`: GFM reads the box's item with the line break the editor holds as a space.
// `|` marks the caret, before and after the key.
for (const [key, before, after, items] of [
  [
    "Tab",
    "- Zero\n- Alpha\n  mo|re\n- Bravo",
    "- Zero\n  - Alpha\n    mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n  more|\n- Bravo",
    "- Zero\n  - Alpha\n    more|\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\nmo|re\n- Bravo",
    "- Zero\n  - Alpha\n  mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n|more\n- Bravo",
    "- Zero\n  - Alpha\n  |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Alpha\n    mo|re\n- Bravo",
    "- Zero\n- Alpha\n  mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Alpha\n    more|\n  - Kid\n- Bravo",
    "- Zero\n- Alpha\n  more|\n  - Kid\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Kid", "Alpha\nmore", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Alpha\nmo|re\n- Bravo",
    "- Zero\n- Alpha\nmo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "1. Zero\n2. Alpha\n   mo|re\n3. Bravo",
    "1. Zero\n   1. Alpha\n      mo|re\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Zero\n   1. Alpha\n      mo|re\n2. Bravo",
    "1. Zero\n1. Alpha\n   mo|re\n2. Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n- [ ] Alpha\n  mo|re\n- [ ] Bravo",
    "- [ ] Zero\n  - [ ] Alpha\n    mo|re\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Alpha\nmore", "Zero", 2, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "> - Zero\n> - Alpha\n>   mo|re\n> - Bravo",
    "> - Zero\n>   - Alpha\n>     mo|re\n> - Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "> - Zero\n> - Alpha\nmo|re\n> - Bravo",
    "> - Zero\n>   - Alpha\n  mo|re\n> - Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n  - One\n  - Alpha\n    mo|re\n- Bravo",
    "- Zero\n  - One\n    - Alpha\n      mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["One", "Zero", 2, null],
      ["Alpha\nmore", "One", 3, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- - Alpha\n    mo|re\n- Bravo",
    "- Zero\n- - Alpha\n    mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["Alpha\nmore", "", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n- - Alpha\n    mo|re\n- Bravo",
    "- Zero\n-\n- Alpha\n  mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n  mo|re\n\n  Para\n- Bravo",
    "- Zero\n  - Alpha\n    mo|re\n\n    Para\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n\n  Para\n  mo|re\n- Bravo",
    "- Zero\n  - Alpha\n\n    Para\n    mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`${key} with the caret on a later line of an item's words moves that item: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const caret = field.selectionStart;
    const edit = listTabEdit(field.value, caret, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

// An item whose marker line holds nothing but its marker, and a task's box, with its words on the
// lines under it, cannot stand right under an item's words: CommonMark reads such a marker as more
// of those words, or `-` as a setext underline that makes them a heading. Where Tab, or Shift+Tab
// on the item before it, puts it there, the box writes it as the Proof editor does, its first line
// of words on the marker line: the editor stores the first row as `* Zero\n  * more even\n* Bravo`,
// the row Shift+Tab lifts Alpha in as `* Zero\n* Alpha\n  * more even\n* Bravo`, in a bullet, `*`,
// `+`, numbered, task and quoted list alike, also after a bare marker. A caret before the words on
// the marker line ends at their start, where the editor's caret stands, also where the key moves
// the item elsewhere; a caret in the words, on their first line too, stays where the person put
// it, moved with them. Where the key moves nothing, the caret stays where it was (`that moves
// nothing keeps the text and the selection`, below). GFM reads the box's item with the line break
// the editor holds as a space. `|` marks the caret, before and after the key.
for (const [key, before, after, items] of [
  [
    "Tab",
    "- Zero\n- |\n  more\n  even\n- Bravo",
    "- Zero\n  - |more\n    even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n|- \n  more\n  even\n- Bravo",
    "- Zero\n  - |more\n    even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- \n  mo|re\n  even\n- Bravo",
    "- Zero\n  - mo|re\n    even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- \n  more\n  ev|en\n- Bravo",
    "- Zero\n  - more\n    ev|en\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "* Zero\n* |\n  more\n  even\n* Bravo",
    "* Zero\n  * |more\n    even\n* Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "+ Zero\n+ \n  mo|re\n+ Bravo",
    "+ Zero\n  + mo|re\n+ Bravo",
    [
      ["Zero", null, 1, null],
      ["more", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "1. Zero\n2. |\n   more\n   even\n3. Bravo",
    "1. Zero\n   1. |more\n      even\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "1) Zero\n2) \n   more\n   ev|en\n3) Bravo",
    "1) Zero\n   1) more\n      ev|en\n3) Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n- [x] |\n  more\n  even\n- [ ] Bravo",
    "- [ ] Zero\n  - [x] |more\n    even\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["more\neven", "Zero", 2, true],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "- [ ] Zero\n- [ ] \n  mo|re\n- [ ] Bravo",
    "- [ ] Zero\n  - [ ] mo|re\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["more", "Zero", 2, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "Tab",
    "- Zero\n-|\n  more\n- Bravo",
    "- Zero\n  - |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "> - Zero\n> - |\n>   more\n> - Bravo",
    "> - Zero\n>   - |more\n> - Bravo",
    [
      ["Zero", null, 1, null],
      ["more", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Al|pha\n  - \n    more\n    even\n- Bravo",
    "- Zero\n- Al|pha\n  - more\n    even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more\neven", "Alpha", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "* Zero\n  * Al|pha\n  * \n    more\n* Bravo",
    "* Zero\n* Al|pha\n  * more\n* Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", "Alpha", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "1. Zero\n   1. Al|pha\n   2. \n      more\n2. Bravo",
    "1. Zero\n1. Al|pha\n   1. more\n2. Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", "Alpha", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Al|pha\n  - [x] \n    more\n- Bravo",
    "- Zero\n- Al|pha\n  - [x] more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", "Alpha", 2, true],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Alpha\n  - |\n    more\n- Bravo",
    "- Zero\n  - Alpha\n- \n  |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Alpha\n  - \n    mo|re\n- Bravo",
    "- Zero\n  - Alpha\n- \n  mo|re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", "Zero", 2, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`${key} writes the words of an item it puts under words on its marker line: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const caret = field.selectionStart;
    const edit = listTabEdit(field.value, caret, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

// Words that open with a mark keep it: the caret from the marker line ends past its opening
// delimiters, where the editor's caret takes the mark, and the editor stores `* Zero\n  *
// **more**\n* Bravo`.
test("Tab puts an item's marked words on its marker line and the caret inside the mark", () => {
  const field = markedBox("- Zero\n|- \n  **more**\n- Bravo");
  const caret = field.selectionStart;
  const edit = listTabEdit(field.value, caret, false);
  if (edit === undefined) throw new Error("The key was not taken");
  field.value = applyEdit(field.value, edit);
  field.setSelectionRange(edit.map(caret), edit.map(caret));
  expectMarked(field, "- Zero\n  - **|more**\n- Bravo");
  expect(itemRuns(field.value)).toEqual([
    [null, [["Zero", ""]]],
    [null, [["more", "strong"]]],
    [null, [["Bravo", ""]]],
  ]);
});

// A first paragraph, task's words, or first list item can join a moved bare marker line.
// Other first blocks keep their lines and get the plain move with no new blank line.
for (const [key, before, after, items] of [
  [
    "Tab",
    "- Zero\n- |\n  - kid\n- Bravo",
    "- Zero\n  - |- kid\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["", "Zero", 2, null],
      ["kid", "", 3, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "* Zero\n* |\n  * kid\n* Bravo",
    "* Zero\n  * |* kid\n* Bravo",
    [
      ["Zero", null, 1, null],
      ["", "Zero", 2, null],
      ["kid", "", 3, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "1. Zero\n2. |\n   1. kid\n3. Bravo",
    "1. Zero\n   1. |1. kid\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["", "Zero", 2, null],
      ["kid", "", 3, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Al|pha\n  - \n    - kid\n- Bravo",
    "- Zero\n- Al|pha\n  - - kid\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["kid", "", 3, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- |\n  ```\n  x\n  ```\n- Bravo",
    "- Zero\n  - |\n    ```\n    x\n    ```\n- Bravo",
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- |\n  > q\n- Bravo",
    "- Zero\n  - |\n    > q\n- Bravo",
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "Tab",
    "- Zero\n- |\n  # h\n- Bravo",
    "- Zero\n  - |\n    # h\n- Bravo",
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`${key} writes an item that opens with another block under words as the editor does: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const caret = field.selectionStart;
    const edit = listTabEdit(field.value, caret, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

// An empty item that opens with a blank line holds nothing more: a paragraph after the blank line
// is no part of it, in GFM and in the editor, but a block of what holds the list. Tab moves only
// its marker line, whether it lands under Zero's words or after Zero's sublist, and the paragraph
// stays where GFM read it, at the column of the blocks that hold the list, where the item Tab
// makes the list's last does not take it in: the editor stores the first row as `* Zero\n\n
// *\n\nmore\n\n* Bravo`. While the moved item is empty, GFM reads its marker under Zero's words as a
// heading underline, where the editor writes a blank line before it; `typed` is GFM's reading with
// `Zed` typed at the caret, the editor's, and the kinds of the blocks of the text follow.
for (const [before, after, typed] of [
  [
    "- Zero\n- |\n\nmore\n- Bravo",
    "- Zero\n  - |\n\nmore\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Zed", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n  - Kid\n- |\n\nmore\n- Bravo",
    "- Zero\n  - Kid\n  - |\n\nmore\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Kid", "Zero", 2, null],
      ["Zed", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`Tab leaves the paragraph after an empty item where GFM reads it: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const caret = field.selectionStart;
    const edit = listTabEdit(field.value, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    const end = field.selectionEnd;
    const words = `${field.value.slice(0, end)}Zed${field.value.slice(end)}`;
    expect(gfmItems(words)).toEqual(typed);
    expect(gfmTree(words).children?.map((block) => block.type)).toEqual([
      "list",
      "paragraph",
      "list",
    ]);
  });
}

/** A node of GFM's tree as far as `outline` reads it: a list's kind and a code block's code too. */
interface OutlineNode extends MarkdownNode {
  readonly ordered?: boolean | null;
  readonly children?: readonly OutlineNode[];
}

/** GFM's reading of `markdown` as an outline of its blocks, in order: a list's items in brackets,
 *  an item's blocks in parentheses, a quote's blocks in brackets, a paragraph as its words and a
 *  code block as its code. */
function outline(markdown: string): string {
  const show = (node: OutlineNode): string => {
    const children = (node.children ?? []).map(show).join(", ");
    if (node.type === "list") return `list${node.ordered === true ? "(ordered)" : ""}[${children}]`;
    if (node.type === "listItem") return `item(${children})`;
    if (node.type === "blockquote") return `quote[${children}]`;
    if (node.type === "paragraph") return `p:${JSON.stringify(paragraphWords(node))}`;
    if (node.type === "code") return `code:${JSON.stringify(node.value)}`;
    return node.type;
  };
  const tree: OutlineNode = gfmTree(markdown);
  return (tree.children ?? []).map(show).join(" / ");
}

// Tab and Shift+Tab change only the lines of the items they move, with the items under them and,
// for Shift+Tab, the later items and blocks it puts in the lifted item, and the blank lines that go
// where an item goes into an empty item: no later line moves to keep its place. The box reads back
// the text the key would write, as it reads its own text (`readsBack`). Where a block outside the
// moved items would then stand in another item, read as another kind of block or with other
// words, or a moved item would not read as that item at its new place with its words, the key
// changes nothing, as on the first item of a list: the text and the caret, or the selection, stay
// as they were. The Proof editor moves the item there and writes some of those blocks otherwise,
// as indented code it writes fenced; a key that changes nothing is held to no editor result. `|`
// marks the caret, or the selection's ends.
for (const [key, before] of [
  // Indented code after an empty item that a blank line ends is a block of what holds the list.
  // The item Tab makes the list's last would take it in, at any column that keeps it code, and so
  // would a later item of the list that the code would then come after, or the item Shift+Tab
  // lifts out of its parent, whose content column it stands four columns past.
  ["Tab", "- a\n  - k\n-|\n\n    code\n\n  more"],
  ["Tab", "1. a\n   1. k\n2.|\n\n    code\n\n   more"],
  ["Tab", "- Zero\n  - a\n    - k\n  -|\n\n      code\n\n    more\n- Bravo"],
  ["Tab", "> - a\n>   - k\n> -|\n>\n>     code\n>\n>   more"],
  ["Tab", "- a\n  - k\n-|\n\n\tcode\n\n  more"],
  ["Tab", "- a\n  - k\n-|\n\n    a ``` b\n\n  more"],
  ["Tab", "- a\n  - k\n-|\n\n    code\n\n  - x\n\n  more"],
  ["Tab", "- a\n\n-|\n\n    - x"],
  ["Tab", "- a\n\n- |\n\n    - x"],
  ["Tab", "- a\n-|\n\n   - x\n\n    code"],
  ["Tab", "- a\n- |b\n- |\n\n    - x"],
  ["Shift+Tab", "-    a\n     - b|\n\n    code"],
  ["Shift+Tab", "-    a\n     - |b\n     - c|\n\n    code"],
  // A later item of the list written at or past the content column of the item Tab then puts
  // right before it, after an empty item that a blank line ends or after an item whose content
  // starts further right, is an item of that list to GFM, and would go on with that item; so
  // would a later item of the parent's list after the item Shift+Tab lifts, and a block after
  // the list. In `- a\n-\n\n  - x`, Tab on the empty item would take `x` into `a`.
  ["Tab", "- a\n-|\n\n  - x"],
  ["Tab", "- a\n-|\n\n  - x\n\n  p"],
  ["Tab", "- a\n-|\n\n   - x\n\n   p"],
  ["Tab", "- a\n  - k\n-|\n\n  - x\n\n  p"],
  ["Tab", "- a\n-|\n\n  - x\n - y"],
  ["Tab", "- a\n-|\n\n  - x\n   - y"],
  ["Tab", "1. a\n2.|\n\n   3. x\n\n   p"],
  ["Tab", "- a\n-|\n\n  - x\n\n    more"],
  ["Tab", "> - a\n> -|\n>\n>   - x\n>\n>   p"],
  ["Tab", "- z\n  - a\n  -|\n\n    - x\n\n    p"],
  ["Tab", "- a\n-   b|\n   - x"],
  ["Tab", "1. a\n2.  b|\n   3. x"],
  ["Tab", "- a\n- |b\n-|\n\n  - x"],
  ["Shift+Tab", "-   a\n    - b|\n  - c"],
  ["Shift+Tab", "10. a\n    1. b|\n   11. c"],
  ["Shift+Tab", "-   a\n    - b|\n\n  p"],
  ["Shift+Tab", "-   a\n    - |b\n    - c|\n  - d"],
  ["Shift+Tab", "-   a\n    - |b\n  - c\n    - d|"],
  ["Shift+Tab", "10. a\n    1. |b\n   11. c\n       1. d|"],
  ["Shift+Tab", "> -   a\n>     - |b\n>   - c\n>     - d|"],
  // A block after the list, written at or past the content column of the item the key makes the
  // list's last or lifts, would go on with that item: a paragraph, an HTML block, a list of
  // another kind with the blocks its items would take in, fenced code and a quote whose later
  // lines stand left of their first, and items of such a list that a selection also reaches. A
  // line after such a paragraph that opens with block syntax, four columns in, is more of its
  // words, and in a quote so is a lazy line after it.
  ["Tab", "- Zero\n- |\n\n  more\n- Bravo"],
  ["Tab", "- Zero\n  - Kid\n- |\n\n  more\n- Bravo"],
  ["Tab", "- a\n-|\n\n  <div>\n</div>"],
  ["Tab", "- a\n-|\n\n  para\n    - x"],
  ["Tab", "> - p\n>   - a\n>   -|\n>\n>     para\n    - x"],
  ["Tab", "- a\n-   |b\n\n  para\n\n    code"],
  ["Tab", "- a\n-\n\n  - |b\n\n  para\n\n    code"],
  ["Shift+Tab", "-    a\n     - |b\n\n  para\n\n    code"],
  ["Tab", "- |a\n-   b|\n\n  para\n\n    code"],
  ["Tab", "- a\n-   |b\n\n  para\n\n  more"],
  ["Tab", "1. a\n   1. k\n2.|\n\n   - x\n\n  more"],
  ["Tab", "- p\n  - a\n    - k\n  -|\n\n    ```\n  x\n    ```"],
  ["Tab", "- p\n  - a\n    - k\n  -|\n\n    > q\n  > r"],
  ["Tab", "- p\n  - a\n    - k\n  -|\n\n    * c\n  * d\n\n    dd"],
  ["Tab", "- p\n  - |a\n    - k\n  -|\n\n    * Charlie\n  * Delta\n\n    more"],
  ["Tab", "- p\n  - |a\n    - k\n  -|\n\n    ```\n  x\n    ```"],
  ["Tab", "- p\n  - |a\n    - k\n  -|\n\n    > q\n  > r"],
  ["Shift+Tab", "-    |a\n     - b|\n\n  * Charlie\n* Delta\n\n  more"],
  ["Shift+Tab", "-    |a\n     - b|\n\n  ```\nx\n  ```"],
  ["Shift+Tab", "-    |a\n     - b|\n\n  > q\n> r"],
  ["Tab", "- p\n  - |a\n  -   b\n\n    * Charlie\n  * Delta\n  * Echo|"],
  ["Shift+Tab", "-  Alpha\n   - |Bravo\n\n  + Charlie\n    + Delta\n   +   Echo|\n\n    Zulu"],
  ["Shift+Tab", "-  Alpha\n   - |Bravo\n\n  + Charlie\n    + Delta\n   + Echo|"],
  ["Tab", "- a\n  - k\n|-\n\n  + x\n  + y|"],
  ["Tab", "- a\n  - k\n|-\n\n  + x\n  + y\n    + z|"],
  ["Tab", "- a\n  - k\n|-\n\n  1. x\n  2. y|"],
  ["Tab", "- a\n  - k\n|-\n\n  + x\n  +\n    more|"],
  ["Tab", "- a\n  - k\n|-\n\n  + x\n    * k1\n\n    *|\n\n      more"],
  ["Tab", "1. a\n   1. k\n|2.\n\n   - x\n   -   y|\n\n  more"],
  ["Tab", "- a\n- |b\n-|\n\n  para"],
  ["Shift+Tab", "-   a\n    - |b\n    - c|\n\n  para"],
  // An item written after an empty item and a blank line goes into that item on Tab (below), but
  // a paragraph after the list at or past the empty item's content column would then go on with
  // it, for a caret and for a selection.
  ["Tab", "- Alpha\n-\n\n  - Bra|vo\n\n  Para"],
  ["Tab", "- Alpha\n-\n\n   - Bra|vo\n\n   Para"],
  ["Tab", "1. Alpha\n2.\n\n   3. Bra|vo\n\n   Para"],
  ["Tab", "> - Alpha\n> -\n>\n>   - Bra|vo\n>\n>   Para"],
  ["Tab", "> - Alpha\n> -\n>\n>    - Bra|vo\n>\n>    Para"],
  ["Tab", "- Alpha\n-\n\n|  - Bravo\n\n  Para"],
  ["Tab", "- Alpha\n-\n\n  - Bravo|\n\n  Para"],
  ["Tab", "- Alpha\n-\n\n  - |Bra|vo\n\n  Para"],
  ["Tab", "1. Alpha\n2.\n\n   3. B|rav|o\n\n   Para"],
  ["Tab", "- Al|pha\n-\n\n  - Bra|vo\n\n  Para"],
  ["Tab", "- Alpha\n-|\n\n  - Bra|vo\n\n  Para"],
  ["Tab", "1. Al|pha\n2.\n\n   3. Bra|vo\n\n   Para"],
  ["Tab", "> - Al|pha\n> -\n>\n>   - Bra|vo\n>\n>   Para"],
] as const) {
  test(`${key} changes nothing where the text it would write reads a block otherwise: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, before);
  });
}

// An item written after an empty item and a blank line is an item of the empty item's list to GFM,
// though it stands at or past the empty item's content column: an item that holds nothing ends at
// a blank line under its marker line. Tab on such an item puts it in the empty item, as the Proof
// editor does, and the blank lines between the two go, since they would end the empty item before
// it: the item goes to the empty item's content column from one, two or three spaces in, in a
// bullet and a numbered list and in a quote, wherever the caret stands on its line and for a
// selection of its words alone, and never stays outside with a new indent. A paragraph after the
// list stays where it stands, left of the empty item's content column, where it stays out of the
// list; one at or past that column would go on with the item and Tab changes nothing (above). The
// editor stores the bullet rows as `* Alpha\n\n* * Bravo\n\nPara` and the numbered rows as
// `1. Alpha\n\n2. 1. Bravo\n\nPara`. GFM reads the items and the blocks as the editor's, right
// after the key and with `Zed` typed at the caret or over the selection, where Bravo's words then
// read `typed`. `|` marks the caret, or the selection's ends, before and after the key.
for (const [before, after, blocks, typed] of [
  [
    "- Alpha\n-\n\n - Bra|vo\n\n Para",
    "- Alpha\n-\n  - Bra|vo\n\n Para",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "- Alpha\n-\n\n  - Bra|vo\n\nPara",
    "- Alpha\n-\n  - Bra|vo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "- Alpha\n-\n\n   - Bra|vo\n\nPara",
    "- Alpha\n-\n  - Bra|vo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "1. Alpha\n2.\n\n 3. Bra|vo\n\n Para",
    "1. Alpha\n2.\n   1. Bra|vo\n\n Para",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "1. Alpha\n2.\n\n  3. Bra|vo\n\n  Para",
    "1. Alpha\n2.\n   1. Bra|vo\n\n  Para",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "1. Alpha\n2.\n\n   3. Bra|vo\n\nPara",
    "1. Alpha\n2.\n   1. Bra|vo\n\nPara",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BraZedvo",
  ],
  [
    "> - Alpha\n> -\n>\n>  - Bra|vo\n>\n>  Para",
    "> - Alpha\n> -\n>   - Bra|vo\n>\n>  Para",
    'quote[list[item(p:"Alpha"), item(list[item(p:"Bravo")])], p:"Para"]',
    "BraZedvo",
  ],
  [
    "> - Alpha\n> -\n>\n>   - Bra|vo\n>\n> Para",
    "> - Alpha\n> -\n>   - Bra|vo\n>\n> Para",
    'quote[list[item(p:"Alpha"), item(list[item(p:"Bravo")])], p:"Para"]',
    "BraZedvo",
  ],
  [
    "> - Alpha\n> -\n>\n>    - Bra|vo\n>\n> Para",
    "> - Alpha\n> -\n>   - Bra|vo\n>\n> Para",
    'quote[list[item(p:"Alpha"), item(list[item(p:"Bravo")])], p:"Para"]',
    "BraZedvo",
  ],
  [
    "- Alpha\n-\n\n|  - Bravo\n\nPara",
    "- Alpha\n-\n  - |Bravo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "ZedBravo",
  ],
  [
    "- Alpha\n-\n\n  - Bravo|\n\nPara",
    "- Alpha\n-\n  - Bravo|\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "BravoZed",
  ],
  [
    "- Alpha\n-\n\n  - |Bra|vo\n\nPara",
    "- Alpha\n-\n  - |Bra|vo\n\nPara",
    'list[item(p:"Alpha"), item(list[item(p:"Bravo")])] / p:"Para"',
    "Zedvo",
  ],
  [
    "1. Alpha\n2.\n\n   3. B|rav|o\n\nPara",
    "1. Alpha\n2.\n   1. B|rav|o\n\nPara",
    'list(ordered)[item(p:"Alpha"), item(list(ordered)[item(p:"Bravo")])] / p:"Para"',
    "BZedo",
  ],
] as const) {
  test(`Tab puts an item written after an empty item and a blank line in that item: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, false);
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual([
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ]);
    expect(outline(field.value)).toBe(blocks);
    const words = `${field.value.slice(0, field.selectionStart)}Zed${field.value.slice(field.selectionEnd)}`;
    expect(gfmItems(words)).toEqual([
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      [typed, "", 2, null],
    ]);
  });
}

// A selection from Alpha's words, or from the empty item, to the words of such a later item moves
// both into Alpha, as the Proof editor does: the empty item goes in Alpha's sublist, and the later
// item, which then stands at Alpha's content column after it, goes there too with no change of its
// indent. The paragraph after the list stays where it stands, out of the list. The editor stores
// the first row as `* Alpha\n\n  *\n  * Bravo\n\nPara`. Until words are typed in the empty item,
// GFM reads its marker under Alpha's words as a heading underline, or a number there as more of
// those words, where the editor writes a blank line before it, and Bravo already stands in Alpha's
// item there. With `Zed` typed in the empty item, whose line `empty` is, GFM reads the items and
// the blocks as the editor's. `|` marks the selection's ends, before and after the key.
for (const [before, after, empty, blocks] of [
  [
    "- Al|pha\n-\n\n  - Bra|vo\n\nPara",
    "- Al|pha\n  - \n\n  - Bra|vo\n\nPara",
    "  - ",
    'list[item(p:"Alpha", list[item(p:"Zed"), item(p:"Bravo")])] / p:"Para"',
  ],
  [
    "- Alpha\n-|\n\n  - Bra|vo\n\nPara",
    "- Alpha\n  - |\n\n  - Bra|vo\n\nPara",
    "  - ",
    'list[item(p:"Alpha", list[item(p:"Zed"), item(p:"Bravo")])] / p:"Para"',
  ],
  [
    "1. Al|pha\n2.\n\n   3. Bra|vo\n\nPara",
    "1. Al|pha\n   1. \n\n   1. Bra|vo\n\nPara",
    "   1. ",
    'list(ordered)[item(p:"Alpha", list(ordered)[item(p:"Zed"), item(p:"Bravo")])] / p:"Para"',
  ],
  [
    "> - Al|pha\n> -\n>\n>   - Bra|vo\n>\n> Para",
    "> - Al|pha\n>   - \n>\n>   - Bra|vo\n>\n> Para",
    ">   - ",
    'quote[list[item(p:"Alpha", list[item(p:"Zed"), item(p:"Bravo")])], p:"Para"]',
  ],
] as const) {
  test(`Tab over a selection from an earlier item to an item written after an empty item and a blank line moves both: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, false);
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
    expect(itemDepth(field.value, "Bravo")).toBe(2);
    const typed = field.value.replace(`\n${empty}\n`, `\n${empty.trimEnd()} Zed\n`);
    expect(gfmItems(typed)).toEqual([
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["Bravo", "Alpha", 2, null],
    ]);
    expect(outline(typed)).toBe(blocks);
  });
}

// Shift+Tab outdents its own item and changes no other item's level. The item's later
// siblings stay at their level as its children, as the Proof editor's lift leaves them: a
// document stores `2. Charlie\n   1. Delta` for the first row. Left as they were, `   3. Delta`
// becomes more of Charlie's paragraph, and `  2. Charlie` follows Bravo out to the first level.
for (const [before, word, later] of [
  ["1. Alpha\n   1. Bravo\n   2. Charlie\n   3. Delta", "Charlie", "Delta"],
  ["- Alpha\n  1. Bravo\n  2. Charlie", "Bravo", "Charlie"],
] as const) {
  test(`Shift+Tab keeps a later sibling's level: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, later)).toBe(2);
    const after = applyListKey(before, before.indexOf(word) + 3, true);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", word)).toBe(1);
    expect(itemDepth(after ?? "", later)).toBe(2);
  });
}

// The document editor's caret is always in an item's words: it has no place in the line's indent,
// quote prefix, marker, padding or task box. A caret there ends at the start of the item's words
// after a key that moves the item, as the editor's does, so the words typed next go into the item;
// a key that moves nothing keeps it where it was (`that moves nothing keeps the text and the
// selection`, below). An item with no words has one place, after its marker, padding and box. A
// caret already at the words stays on the same characters.
for (const { before, caret, outdent, after, place } of [
  { after: "- Alpha\n  - Bravo", before: "- Alpha\n- Bravo", caret: 8, outdent: false, place: 12 },
  { after: "- Alpha\n  - Bravo", before: "- Alpha\n- Bravo", caret: 9, outdent: false, place: 12 },
  { after: "- Alpha\n  - Bravo", before: "- Alpha\n- Bravo", caret: 10, outdent: false, place: 12 },
  { after: "- Alpha\n- Bravo", before: "- Alpha\n  - Bravo", caret: 8, outdent: true, place: 10 },
  { after: "- Alpha\n- Bravo", before: "- Alpha\n  - Bravo", caret: 9, outdent: true, place: 10 },
  {
    after: "- [ ] Alpha\n  - [x] Bravo",
    before: "- [ ] Alpha\n- [x] Bravo",
    caret: 15,
    outdent: false,
    place: 20,
  },
  {
    after: "> - Alpha\n>   - Bravo",
    before: "> - Alpha\n> - Bravo",
    caret: 10,
    outdent: false,
    place: 16,
  },
  { after: "- Alpha\n  - ", before: "- Alpha\n- ", caret: 8, outdent: false, place: 12 },
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} ends at the item's words: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(place);
  });
}

// Where an item's words open with strong, emphasis, strikethrough, a link or a full reference link
// `[words][label]`, the editor's caret at their start takes that mark, so the words typed there
// join it; it does not take a code span's. A caret the key moves from before the words on their
// line, with the item, ends past the opening delimiters of those marks, and before a code span's
// backtick. A caret the person put at the start of the words, before those delimiters, or inside
// them, stays where it was, moved only with the text the key changes.
for (const [before, caret, outdent, after, place] of [
  ["- Alpha\n- **Bravo**", 8, false, "- Alpha\n  - **Bravo**", 14],
  ["- Alpha\n- *Bravo*", 9, false, "- Alpha\n  - *Bravo*", 13],
  ["- Alpha\n- ~~Bravo~~", 10, false, "- Alpha\n  - ~~Bravo~~", 12],
  [
    "- Alpha\n- [Bravo](https://example.com)",
    8,
    false,
    "- Alpha\n  - [Bravo](https://example.com)",
    13,
  ],
  ["- Alpha\n- `Bravo`", 8, false, "- Alpha\n  - `Bravo`", 12],
  ["- Alpha\n  - **Bravo**", 8, true, "- Alpha\n- **Bravo**", 12],
  ["- Alpha\n- **Bravo**", 11, false, "- Alpha\n  - **Bravo**", 13],
  ["- Alpha\n- ~~Bravo~~", 11, false, "- Alpha\n  - ~~Bravo~~", 13],
  ["- Alpha\n  - **Bravo**", 13, true, "- Alpha\n- **Bravo**", 11],
  [
    "- Alpha\n- [ref text][r]\n\n[r]: https://example.com",
    8,
    false,
    "- Alpha\n  - [ref text][r]\n\n[r]: https://example.com",
    13,
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} ends past the opening delimiters of the item's words only from before them: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(place);
  });
}

// Where the key moves nothing, as Tab on the first item of a list, Shift+Tab on an item at the
// first level, and Tab at a bare marker the box reads as the first item of its parent's sublist,
// the key is taken, and the text, the caret and the selection stay where they were: no move to the
// start of the item's words, and no space after a bare marker, which go with a move of the item.
// That holds for a caret at the line's start, in the marker, in a task's box, before a mark's or a
// link's delimiters and on a marker line whose words open on the next line, and for an end of a
// selection there. `|` marks the caret, or the selection's ends, before and after the key.
for (const [key, before] of [
  ["Tab", "|- Alpha\n- Bravo"],
  ["Tab", "-| Alpha\n- Bravo"],
  ["Tab", "- [|x] Alpha\n- Bravo"],
  ["Tab", "|- **Bravo**"],
  ["Tab", "|- [ref text][r]\n\n[r]: https://example.com"],
  ["Tab", "- |\n  more\n- Bravo"],
  ["Tab", "* Alpha\n|  *\n* Charlie"],
  ["Tab", "* Alpha\n  *|\n* Charlie"],
  ["Tab", "+ Alpha\n|  +\n+ Charlie"],
  ["Tab", "1. Alpha\n|   1.\n2. Charlie"],
  ["Shift+Tab", "- Alpha\n|- Bravo"],
  ["Shift+Tab", "- Alpha\n-| Bravo"],
  ["Tab", "|- Alpha|\n- Bravo"],
  ["Tab", "- Al|pha\n-| Bravo"],
  ["Shift+Tab", "- Alpha\n|- Bra|vo"],
] as const) {
  test(`${key} that moves nothing keeps the text and the selection: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, before);
  });
}

// A full reference link is a mark over its words, as a link `[words](address)` is: a caret inside
// its words stays there after the key, and the words typed there join the link, as the editor's
// do, while its label stays.
test("Tab keeps a caret inside a full reference link's words", () => {
  const before = "- Alpha\n- [ref text][r]\n\n[r]: https://example.com";
  const edit = listTabEdit(before, 12, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(before, edit);
  expect(moved).toBe("- Alpha\n  - [ref text][r]\n\n[r]: https://example.com");
  expect(edit.map(12)).toBe(14);
  expect(itemRuns(`${moved.slice(0, 14)}Zed${moved.slice(14)}`)).toEqual([
    [null, [["Alpha", ""]]],
    [null, [["rZedef text", "linkReference"]]],
  ]);
});

// The words of a collapsed `[words][]` or shortcut `[words]` reference link are its label, and
// words typed into them would make a label that no definition matches. So a caret the key puts at
// the start of such words stays before the `[`, where the editor's would stand inside the link.
for (const [before, after] of [
  [
    "- Alpha\n- [ref text][]\n\n[ref text]: https://example.com",
    "- Alpha\n  - [ref text][]\n\n[ref text]: https://example.com",
  ],
  [
    "- Alpha\n- [ref text]\n\n[ref text]: https://example.com",
    "- Alpha\n  - [ref text]\n\n[ref text]: https://example.com",
  ],
] as const) {
  test(`Tab with the caret at the line start ends before a collapsed or shortcut reference link: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, 8, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(8)).toBe(12);
  });
}

// The editor has no place inside a picture, an inline HTML tag, an escape or a character
// reference, and the box keeps an autolink, a bare web address, a collapsed or shortcut reference
// link, and a code span whose split there would change its code whole too, as one unit. The key
// keeps a caret inside one where it was, moved only with the text the key changes, also where the
// key moves nothing.
for (const [before, caret, after, kept] of [
  [
    "- Alpha\n- a ![alt](https://example.com/a.png) c",
    17,
    "- Alpha\n  - a ![alt](https://example.com/a.png) c",
    19,
  ],
  [
    "- Alpha\n- a ![alt](https://example.com/a.png) c",
    40,
    "- Alpha\n  - a ![alt](https://example.com/a.png) c",
    42,
  ],
  ["- a ![alt](https://example.com/a.png) c", 7, "- a ![alt](https://example.com/a.png) c", 7],
  ["- Alpha\n- a <b>bold</b>", 14, "- Alpha\n  - a <b>bold</b>", 16],
  ["- Alpha\n- a <https://example.com>", 15, "- Alpha\n  - a <https://example.com>", 17],
  ["- Alpha\n- a https://example.com", 25, "- Alpha\n  - a https://example.com", 27],
  [
    "- Alpha\n- [link][]\n\n[link]: https://example.com",
    12,
    "- Alpha\n  - [link][]\n\n[link]: https://example.com",
    14,
  ],
  ["- Alpha\n- a \\*b", 13, "- Alpha\n  - a \\*b", 15],
  ["- Alpha\n- a ``x`y``", 15, "- Alpha\n  - a ``x`y``", 17],
  ["- Alpha\n- x &amp; z", 16, "- Alpha\n  - x &amp; z", 18],
  ["- Alpha\n- x &#123; z", 15, "- Alpha\n  - x &#123; z", 17],
  ["- Alpha\n- x &#x7B; z", 16, "- Alpha\n  - x &#x7B; z", 18],
] as const) {
  test(`Tab with the caret at ${caret} inside a unit keeps the caret there: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    expect(edit.map(caret)).toBe(kept);
  });
}

// A name HTML does not know makes no character reference, so `&foo;` is five characters of the
// words, and a caret inside it stays where it stands.
test("Tab keeps a caret inside an unknown name after `&`", () => {
  const edit = listTabEdit("- Alpha\n- x &foo; z", 14, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(applyEdit("- Alpha\n- x &foo; z", edit)).toBe("- Alpha\n  - x &foo; z");
  expect(edit.map(14)).toBe(16);
});

// On a line of two markers, a caret past the place after the first marker stands in the inner
// item, as the editor's does, and the keys move that item. It is the first item of its list, so
// Tab moves nothing, and Shift+Tab lifts it out after the item it stood in, which is left empty,
// with the items after it in its list as its children. An item after it moves by it. The lifted
// item's new line keeps the line's quotes, and a quote with no blank after its `>` takes one there
// where spaces follow it, so the lifted item stays in each item the line stands in.
for (const [before, caret, outdent, after, place, items] of [
  [
    "- One\n- - Bravo",
    10,
    false,
    "- One\n- - Bravo",
    10,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- One\n- 1. Bravo",
    11,
    false,
    "- One\n- 1. Bravo",
    11,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "1. One\n2. - Bravo",
    12,
    false,
    "1. One\n2. - Bravo",
    12,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- One\n- - ",
    10,
    false,
    "- One\n- - ",
    10,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["", "", 2, null],
    ],
  ],
  [
    "- - Bravo",
    6,
    true,
    "-\n- Bravo",
    6,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo",
    3,
    true,
    "-\n- Bravo",
    4,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo\n  - Kid\n  more",
    4,
    true,
    "-\n- Bravo\n  - Kid\n  more",
    4,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
      ["Kid\nmore", "Bravo", 2, null],
    ],
  ],
  [
    "1. One\n2. - Bravo",
    12,
    true,
    "1. One\n2.\n- Bravo",
    12,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. - Bravo",
    5,
    true,
    "1.\n- Bravo",
    5,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- 1. Bravo",
    5,
    true,
    "-\n1. Bravo",
    5,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - - Bravo",
    6,
    true,
    "- -\n  - Bravo",
    8,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- - ",
    4,
    true,
    "-\n- ",
    4,
    [
      ["", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  [
    "> - - Bravo",
    6,
    true,
    "> -\n> - Bravo",
    8,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    ">- - Bravo",
    5,
    true,
    ">-\n>- Bravo",
    6,
    [
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    ">- > - - Bravo",
    9,
    true,
    ">- > -\n>   > - Bravo",
    15,
    [
      ["", null, 1, null],
      ["", "", 2, null],
      ["Bravo", "", 2, null],
    ],
  ],
  [
    "- - A\n  - B",
    10,
    false,
    "- - A\n    - B",
    12,
    [
      ["", null, 1, null],
      ["A", "", 2, null],
      ["B", "A", 3, null],
    ],
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} with the caret at ${caret} on a line of two markers moves the inner item: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    expect(edit.map(caret)).toBe(place);
    expect(gfmItems(moved)).toEqual(items);
  });
}

// At the nesting limit Tab moves nothing: it is taken, and the text and a caret at the item's line
// start stay as they were.
test("Tab at the nesting limit keeps the text and the caret", () => {
  const levels = maxBlockNesting / 2;
  const lines = Array.from(
    { length: levels },
    (_, index) => `${"  ".repeat(index)}- Level${index}`
  );
  lines.push(`${"  ".repeat(levels - 1)}- Target`);
  const before = lines.join("\n");
  const caret = before.lastIndexOf("\n") + 1;
  const edit = listTabEdit(before, caret, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(edit.replacement).toBe("");
  expect(edit.map(caret)).toBe(caret);
});

// The box makes a key's edit with one native insertText, so one undo takes it back; a key taken
// with no change makes no command, so it adds no undo step. Where the key moves an item, a caret,
// or an end of a selection, that stood before an item's words on their line ends where the
// editor's caret stands: at the start of the words, past the opening delimiters of a mark they
// open with. Where the key moves nothing, as on a list's first item, every caret and end stays
// where it was. Any other caret or end stays where the person put it, moved only by the indent the
// key adds or takes away, at the start of the words before a mark's delimiters, inside an autolink
// or a picture alike. The newline key at those places still puts its caret where the editor's
// stands: past the opening delimiters of the new item's words, before an autolink the split leaves
// whole, and at the start of the new item's words. A caret on a later line of an item's words, in
// them or in the line's indent, stays where the person put it after Tab and Shift+Tab, which move
// that item or are taken with no change, and the newline key, which splits the item there, ends it
// at the start of the new item's words. At an empty item's bare marker, the space the key writes
// after it where it moves the item is part of the same command. `|` marks the caret, or the
// selection's ends, before and after the key.
for (const [key, before, after, made] of [
  ["Tab", "- Alpha\n|- Bravo", "- Alpha\n  - |Bravo", 1],
  ["Tab", "|- Alpha\n- Bravo", "|- Alpha\n- Bravo", 0],
  ["Tab", "|- **Bravo**", "|- **Bravo**", 0],
  [
    "Tab",
    "- a ![a|lt](https://example.com/a.png) c",
    "- a ![a|lt](https://example.com/a.png) c",
    0,
  ],
  ["Tab", "|- **Bold text** Alpha", "|- **Bold text** Alpha", 0],
  ["Tab", "- |**Bold text** Alpha", "- |**Bold text** Alpha", 0],
  ["Tab", "- Alpha\n- |**Bravo**", "- Alpha\n  - |**Bravo**", 1],
  ["Shift+Tab", "- Alpha\n  - |**Bravo**", "- Alpha\n- |**Bravo**", 1],
  ["Enter", "- Alpha\n- |**Bravo**", "- Alpha\n- \n- **|Bravo**", 1],
  ["Tab", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n  - a <ht|tps://example.com>", 1],
  ["Shift+Tab", "- Alpha\n  - a <ht|tps://example.com>", "- Alpha\n- a <ht|tps://example.com>", 1],
  ["Enter", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n- a \n- |<https://example.com>", 1],
  ["Tab", "1. Alpha\n2|. Bravo", "1. Alpha\n   1. |Bravo", 1],
  ["Shift+Tab", "1. Alpha\n   1|. Bravo", "1. Alpha\n1. |Bravo", 1],
  ["Enter", "1. Alpha\n2|. Bravo", "1. Alpha\n2. \n3. |Bravo", 1],
  ["Tab", "- One\n-| Tw|o\n- Three", "- One\n  - |Tw|o\n- Three", 1],
  [
    "Shift+Tab",
    "- [ ] One\n  - [| ] Two\n  - [ ] Th|ree",
    "- [ ] One\n- [ ] |Two\n- [ ] Th|ree",
    1,
  ],
  ["Tab", "- |One\n-| Two", "- |One\n-| Two", 0],
  ["Tab", "- Zero\n- Alpha\n  mo|re", "- Zero\n  - Alpha\n    mo|re", 1],
  ["Shift+Tab", "- Zero\n  - Alpha\nmo|re", "- Zero\n- Alpha\nmo|re", 1],
  ["Tab", "- Alpha\n | more", "- Alpha\n | more", 0],
  ["Enter", "- Zero\n- Alpha\n | more", "- Zero\n- Alpha\n- |more", 1],
  ["Tab", "* Alpha\n|  *\n* Charlie", "* Alpha\n|  *\n* Charlie", 0],
  ["Shift+Tab", "* Alpha\n|  *\n* Charlie", "* Alpha\n* |\n* Charlie", 1],
] as const) {
  test(`${key} puts the caret where the editor's caret stands: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { commands, restore } = standInExecCommand(field);
    try {
      const event = new KeyboardEvent("keydown", {
        cancelable: true,
        key: key === "Enter" ? "Enter" : "Tab",
        shiftKey: key === "Shift+Tab",
      });
      const taken =
        key === "Enter"
          ? textareaListNewline(event, field, "Enter")
          : textareaListKey(event, field);
      expect(taken).toBe(true);
      expect(event.defaultPrevented).toBe(true);
      expect(commands).toHaveLength(made);
      expectMarked(field, after);
    } finally {
      restore();
    }
  });
}

// A row of a table is no list item line, also where the table starts on an item's marker line: in
// a table inside an item, Tab and Shift+Tab are the browser's own, as in a table outside a list,
// where the Proof editor's Tab moves between cells and is no list key. That holds in a header
// cell, in the delimiter row and in a body cell, on a marker line where the table starts, in a
// sublist and in a numbered list. Each caret stands right after `mark`; a table's own `|` would
// read as a caret mark, so these rows place the caret by its offset.
for (const [text, mark] of [
  ["- Alpha\n\n  | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo", "| 1"],
  ["- Alpha\n\n  | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo", "| a"],
  ["- | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo", "| a"],
  ["- Alpha\n  - | a | b |\n    | - | - |\n- Bravo", "| a"],
  ["1. Alpha\n\n   | a | b |\n   | - | - |\n2. Bravo", "| a"],
  ["1. Alpha\n\n   | a | b |\n   | - | - |\n2. Bravo", "| -"],
] as const) {
  for (const outdent of [false, true]) {
    test(`${outdent ? "Shift+Tab" : "Tab"} in a table row is the browser's own: ${JSON.stringify(text)} after ${JSON.stringify(mark)}`, () => {
      const caret = text.indexOf(mark) + mark.length;
      expect(listSelectionTabEdit(text, caret, caret, outdent)).toBeUndefined();
    });
  }
}

// The lines of a table make no item touched: a selection whose ends are both in the rows of one
// table is the browser's own, on the lines under an item's words and on a marker line where the
// table starts alike. A selection that also holds an item's words moves that item as before:
// Tab moves Bravo alone into Alpha. One that reaches a table's item from an earlier line crosses
// the empty first paragraph the editor holds before that table, as before a heading, quote or code
// on an item's marker line, and moves that item too: Shift+Tab over Alpha's words and the table of
// the item in Alpha lifts the table's item, while Alpha stays at the first level. Each end stands
// right after its mark.
for (const [text, fromMark, toMark] of [
  ["- Alpha\n\n  | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo", "| a", "| 1"],
  ["- | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo", "| a", "| 1"],
] as const) {
  for (const outdent of [false, true]) {
    test(`${outdent ? "Shift+Tab" : "Tab"} over table rows alone is the browser's own: ${JSON.stringify(text)}`, () => {
      const from = text.indexOf(fromMark) + fromMark.length;
      const to = text.indexOf(toMark) + toMark.length;
      expect(listSelectionTabEdit(text, from, to, outdent)).toBeUndefined();
    });
  }
}

test("Tab over a table row and the next item's words moves that item alone", () => {
  const text = "- Alpha\n\n  | a | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo";
  const from = text.indexOf("| 1") + "| 1".length;
  const to = text.indexOf("Bravo") + "Bra".length;
  const edit = listSelectionTabEdit(text, from, to, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  expect(moved).toBe("- Alpha\n\n  | a | b |\n  | - | - |\n  | 1 | 2 |\n  - Bravo");
  expect(moved.slice(edit.map(from), edit.map(to))).toBe(" | 2 |\n  - Bra");
});

test("Shift+Tab over an item's words and a marker-line table of the item in it lifts the table's item", () => {
  const text = "- Alpha\n  - | a | b |\n    | - | - |\n- Bravo";
  const from = text.indexOf("Alpha") + 2;
  const to = text.indexOf("| a") + "| a".length;
  const edit = listSelectionTabEdit(text, from, to, true);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(applyEdit(text, edit)).toBe("- Alpha\n- | a | b |\n  | - | - |\n- Bravo");
  expect([edit.map(from), edit.map(to)]).toEqual([from, to - 2]);
});

/** The blocks GFM reads in `markdown`, its tables included, or in the quote it opens with, each
 *  paragraph as its words and each other block as its type (`blockWords`). */
function outerBlocks(markdown: string): string[] {
  const root = fromMarkdown(markdown, TABLES);
  const first = root.children[0];
  return blockWords(first?.type === "blockquote" ? first : root);
}

// A table ends the item that holds it where GFM ends it: a line after the table's rows that is
// written left of the item's content column is no row of the table, which takes no lazy line, and
// stands outside the list. Tab plans the move in the reading its read-back reads, so it moves `b`
// and the table's rows into `a` and leaves that line where it stands, in a bullet and a numbered
// list and in a quote, for a caret at the end of `b` and a selection of it. GFM reads that line as
// a paragraph after the list before the key and after it.
for (const [before, after] of [
  [
    "- a\n- b\n\n  | c | d |\n  | - | - |\nx | y",
    "- a\n  - b\n\n    | c | d |\n    | - | - |\nx | y",
  ],
  [
    "1. a\n2. b\n\n   | c | d |\n   | - | - |\nx | y",
    "1. a\n   1. b\n\n      | c | d |\n      | - | - |\nx | y",
  ],
  [
    "> - a\n> - b\n>\n>   | c | d |\n>   | - | - |\n> x | y",
    "> - a\n>   - b\n>\n>     | c | d |\n>     | - | - |\n> x | y",
  ],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Tab moves an item that ends with a table and leaves the line after the table: ${JSON.stringify(before)}`, () => {
      const at = before.indexOf("b\n");
      const edit =
        mode === "caret"
          ? listTabEdit(before, at + 1, false)
          : listSelectionTabEdit(before, at, at + 1, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      for (const markdown of [before, moved]) {
        expect(outerBlocks(markdown)).toEqual(["list", "x | y"]);
      }
      expect(edit.map(at + 1)).toBe(moved.indexOf("b\n") + 1);
    });
  }
}

// A list item line is a line of the item's own paragraph only, so a line of a heading, a quote or
// code inside an item is none, as a table's row is: there Tab and Shift+Tab are the browser's own,
// as outside a list, where the Proof editor's list Tab moves only the items whose own paragraphs
// its caret touches. That holds where the block starts on the item's marker line, the caret before
// the marker too, and on a later line of the item, for a heading written with `#` or underlined
// with `===`, a quote, fenced code and indented code, in a bullet, a numbered and a task list, in
// a sublist and in a quote that holds the list. Each caret stands right after `mark`.
for (const [text, mark] of [
  ["- # Heading\n- Bravo", "# Head"],
  ["- > quoted words\n- Bravo", "> quoted"],
  ["1. ## Heading\n2. Bravo", "## Head"],
  ["- Zero\n- # Title\n- Bravo", "Zero\n"],
  ["- Zero\n  - > a b\n- Bravo", "> a"],
  ["- Zero\n- ```js\n  code\n  ```\n- Bravo", "```js"],
  ["- Zero\n- ```js\n  code\n  ```\n- Bravo", "co"],
  ["- Zero\n- Title\n  ===\n- Bravo", "Ti"],
  ["- Alpha\n  # Heading\n- Bravo", "# Head"],
  ["- Alpha\n  > quoted words\n- Bravo", "> quoted"],
  ["- Zero\n  - >\n    > - b\n- Bravo", "  - >"],
  ["- Zero\n  - >\n    > b\n- Bravo", "  - "],
  ["- Alpha\n\n      code\n- Bravo", "co"],
  ["- Alpha\n  ```\n  code\n  ```\n- Bravo", "co"],
  ["- [ ] Zero\n- [ ] Alpha\n  > quoted\n- [ ] Bravo", "> quo"],
  ["> - Zero\n> - # Title\n> - Bravo", "# Ti"],
  ["> - Zero\n> - > a b\n> - Bravo", "> a"],
  ["> - Zero\n>   - >\n>     > - b\n> - Bravo", "  - >"],
] as const) {
  for (const outdent of [false, true]) {
    test(`${outdent ? "Shift+Tab" : "Tab"} in a heading, a quote or code inside an item is the browser's own: ${JSON.stringify(text)} after ${JSON.stringify(mark)}`, () => {
      const caret = text.indexOf(mark) + mark.length;
      expect(listSelectionTabEdit(text, caret, caret, outdent)).toBeUndefined();
    });
  }
}

// Those lines make no item touched: a selection that holds only lines of a heading, a quote or code
// inside an item is the browser's own, from the start of the item's marker line or of the block's
// words on it, and on later lines of an item alike. Each end stands right after its mark.
for (const [text, fromMark, toMark] of [
  ["- Zero\n- # Title\n- Bravo", "Zero\n", "Title"],
  ["- Zero\n- # Title\n- Bravo", "Zero\n- ", "Title"],
  ["- Zero\n- > a\n  > b\n- Bravo", "Zero\n", "> b"],
  ["- Zero\n- ```js\n  code\n  ```\n- Bravo", "Zero\n", "co"],
  ["- Zero\n- Alpha\n  > q\n  > r\n- Bravo", "> q", "> r"],
] as const) {
  for (const outdent of [false, true]) {
    test(`${outdent ? "Shift+Tab" : "Tab"} over the lines of a heading, a quote or code alone is the browser's own: ${JSON.stringify(text)} from ${JSON.stringify(fromMark)}`, () => {
      const from = text.indexOf(fromMark) + fromMark.length;
      const to = text.indexOf(toMark) + toMark.length;
      expect(listSelectionTabEdit(text, from, to, outdent)).toBeUndefined();
    });
  }
}

// The Proof editor holds an empty first paragraph before a heading, a quote, code or a table on an
// item's marker line, and its list Tab counts that paragraph: a selection from an item's words into
// such a block crosses it, and the key moves that item too, while one that starts on the block's
// line moves only the items after it whose words it holds. The editor stores `* Zero\n  * Alpha\n
//   * # Title\n* Charlie` for the first row, `* Zero\n* # Title\n  * Charlie` for the third, and
// the table row with the table's item in Zero after Alpha, the table on the line under its marker.
// Each end stands right after its mark.
for (const [key, text, fromMark, toMark, after] of [
  [
    "Tab",
    "- Zero\n- Alpha\n- # Title\n- Charlie",
    "- Al",
    "# Ti",
    "- Zero\n  - Alpha\n  - # Title\n- Charlie",
  ],
  [
    "Shift+Tab",
    "- Zero\n  - Alpha\n  - # Title\n- Bravo",
    "- Al",
    "# Ti",
    "- Zero\n- Alpha\n- # Title\n- Bravo",
  ],
  [
    "Tab",
    "- Zero\n- Alpha\n- | Cell | Box |\n  | --- | --- |\n- Charlie",
    "- Al",
    "| Ce",
    "- Zero\n  - Alpha\n  - | Cell | Box |\n    | --- | --- |\n- Charlie",
  ],
  ["Tab", "- Zero\n- # Title\n- Charlie", "Zero\n", "Char", "- Zero\n- # Title\n  - Charlie"],
  [
    "Shift+Tab",
    "- Zero\n  - # Title\n  - Charlie",
    "Zero\n",
    "Char",
    "- Zero\n  - # Title\n- Charlie",
  ],
] as const) {
  test(`${key} over a heading or a table on an item's marker line moves the items whose words the selection holds or crosses to it: ${JSON.stringify(text)} from ${JSON.stringify(fromMark)}`, () => {
    const from = text.indexOf(fromMark) + fromMark.length;
    const to = text.indexOf(toMark) + toMark.length;
    const edit = listSelectionTabEdit(text, from, to, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(text, edit)).toBe(after);
  });
}

/** `marked` without its `|` marks, and the selection they put: the caret at the one, or the text
 *  between the two. */
function selectionMarks(marked: string) {
  const from = marked.indexOf("|");
  const second = marked.indexOf("|", from + 1);
  return { from, text: marked.replaceAll("|", ""), to: second === -1 ? from : second - 1 };
}

/** How many list items GFM reads around the item that opens with the reference definition in
 *  `markdown`, itself counted; 0 where no item opens with one. */
function definitionItemDepth(markdown: string): number {
  const depth = (node: MarkdownNode, items: number): number => {
    const inner = node.type === "listItem" ? items + 1 : items;
    if (node.type === "listItem" && node.children?.[0]?.type === "definition") return inner;
    for (const child of node.children ?? []) {
      const found = depth(child, inner);
      if (found > 0) return found;
    }
    return 0;
  };
  return depth(gfmTree(markdown), 0);
}

// A link reference definition that opens an item on its marker line is none of the blocks whose
// lines are no list item line: the line is the item's, as the item is a list item, so Tab and
// Shift+Tab move the item with the definition and the blocks after it, from a caret anywhere on
// that line and from a selection that starts on it, as they move an item with its blocks. A caret
// before the definition, or an end of the selection before an item's words, ends at the start of
// the definition or of those words. On the first item of a list Tab, and at the first level
// Shift+Tab, change nothing and are taken. GFM reads the definition as the first block of the
// moved item, one level deeper or less. `|` marks the caret, or the two ends of the selection,
// before the key and after it.
for (const [key, before, after] of [
  ["Tab", "|- [r]: /u\n  - b", "|- [r]: /u\n  - b"],
  ["Tab", "-| [r]: /u\n  - b", "-| [r]: /u\n  - b"],
  ["Tab", "- |[r]: /u\n  - b", "- |[r]: /u\n  - b"],
  ["Tab", "- [r]|: /u\n  - b", "- [r]|: /u\n  - b"],
  ["Tab", "- [r]: /u|\n  - b", "- [r]: /u|\n  - b"],
  ["Tab", "|- [r]: /u\n|  - b", "|- [r]: /u\n|  - b"],
  ["Tab", "|- [r]: /u\n  -| b", "|- [r]: /u\n  -| b"],
  ["Tab", "-| [r]: /u\n  - |b", "-| [r]: /u\n  - |b"],
  ["Tab", "- |[r]: /u\n  - |b", "- |[r]: /u\n  - |b"],
  ["Tab", "|- [r]: /u\n\n  - b", "|- [r]: /u\n\n  - b"],
  ["Tab", "|- [r]: /u\n\n|  - b", "|- [r]: /u\n\n|  - b"],
  ["Tab", "- a\n  |- [r]: /u\n    - b", "- a\n  |- [r]: /u\n    - b"],
  ["Shift+Tab", "|- [r]: /u\n  - b", "|- [r]: /u\n  - b"],
  ["Shift+Tab", "- [r]|: /u\n  - b", "- [r]|: /u\n  - b"],
  ["Shift+Tab", "|- [r]: /u\n|  - b", "|- [r]: /u\n|  - b"],
  ["Shift+Tab", "- |[r]: /u\n  - |b", "- |[r]: /u\n  - |b"],
  ["Shift+Tab", "|- [r]: /u\n\n  - b", "|- [r]: /u\n\n  - b"],
  ["Shift+Tab", "-| [r]: /u\n\n  -| b", "-| [r]: /u\n\n  -| b"],
  ["Tab", "- a\n|- [r]: /u\n  - b", "- a\n  - |[r]: /u\n    - b"],
  ["Tab", "- a\n- [r]|: /u\n  - b", "- a\n  - [r]|: /u\n    - b"],
  ["Tab", "- a\n- [r]: /u|\n  - b", "- a\n  - [r]: /u|\n    - b"],
  ["Tab", "- a\n|- [r]: /u\n  - |b", "- a\n  - |[r]: /u\n    - |b"],
  ["Tab", "- a\n- [r|]: /u\n  - |b", "- a\n  - [r|]: /u\n    - |b"],
  ["Tab", "- a\n- [|r]|: /u\n  - b", "- a\n  - [|r]|: /u\n    - b"],
  ["Tab", "- a\n- |[r]: /u\n\n  - b", "- a\n  - |[r]: /u\n\n    - b"],
  ["Tab", "1. a\n|2. [r]: /u\n   - b", "1. a\n   1. |[r]: /u\n      - b"],
  ["Tab", "> - a\n> |- [r]: /u\n>   - b", "> - a\n>   - |[r]: /u\n>     - b"],
  ["Shift+Tab", "- a\n  |- [r]: /u\n    - b", "- a\n- |[r]: /u\n  - b"],
  ["Shift+Tab", "- a\n  - [r]|: /u\n    - b", "- a\n- [r]|: /u\n  - b"],
  ["Shift+Tab", "- a\n  |- [r]: /u\n    - |b", "- a\n- |[r]: /u\n  - |b"],
  ["Shift+Tab", "- a\n  - |[r]: /u\n\n    - b", "- a\n- |[r]: /u\n\n  - b"],
  ["Shift+Tab", "> - a\n>   |- [r]: /u\n>     - b", "> - a\n> - |[r]: /u\n>   - b"],
  ["Tab", "- [r]: /u|\n|  - b", "- [r]: /u|\n|  - b"],
  ["Shift+Tab", "- [r]: /u|\n|  - b", "- [r]: /u|\n|  - b"],
  ["Tab", "- a\n- [r]: /u|\n|  - b", "- a\n  - [r]: /u|\n    - |b"],
  ["Shift+Tab", "- a\n  - [r]: /u|\n|    - b", "- a\n- [r]: /u|\n  - |b"],
] as const) {
  test(`${key} on the marker line of an item that opens with a reference definition acts on the item: ${JSON.stringify(before)}`, () => {
    const { from, text, to } = selectionMarks(before);
    const edit = listSelectionTabEdit(text, from, to, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = selectionMarks(after);
    expect(applyEdit(text, edit)).toBe(moved.text);
    expect([edit.map(from), edit.map(to)]).toEqual([moved.from, moved.to]);
    const by = moved.text === text ? 0 : key === "Tab" ? 1 : -1;
    expect(definitionItemDepth(text)).toBeGreaterThan(0);
    expect(definitionItemDepth(moved.text)).toBe(definitionItemDepth(text) + by);
  });
}

// A list in a quote that opens an item on its marker line, as in `- a` / `- > - q`, holds the
// line's list item, `q`'s: the outer item has none there, as the editor holds an empty first
// paragraph before the quote. Tab and Shift+Tab act on `q`'s item, the first of its list at the
// quote's first level, so they change nothing and are taken, keeping the focus, as the editor's
// leave the document, with the caret before the quote, before `q`'s words or after them.
for (const outdent of [false, true]) {
  for (const caret of [6, 10, 11]) {
    test(`${outdent ? "Shift+Tab" : "Tab"} on a list item in a quote on an item's marker line acts on that item: at ${caret}`, () => {
      const edit = listSelectionTabEdit("- a\n- > - q", caret, caret, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      expect(changesNothing(edit)).toBe(true);
    });
  }
}

// So it is for the innermost item at any depth of quotes and lists on the line, in quotes nested
// on it and in a quote in an item of a quote: Tab and Shift+Tab change nothing on `q`, the first
// of its list, and Shift+Tab lifts a later item of that list's sublist inside those quotes, as the
// editor does, where it would otherwise act on the outer item.
for (const outdent of [false, true]) {
  for (const text of ["- a\n- > > - q", "- a\n- > - > - q"]) {
    test(`${outdent ? "Shift+Tab" : "Tab"} on the innermost list item on an item's marker line acts on that item: ${JSON.stringify(text)}`, () => {
      const edit = listSelectionTabEdit(text, text.length, text.length, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      expect(changesNothing(edit)).toBe(true);
    });
  }
}
test("Shift+Tab lifts an item of a sublist in quotes nested on an item's marker line", () => {
  const text = "- a\n- > > - p\n  > >   - q";
  const edit = listSelectionTabEdit(text, text.length, text.length, true);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(applyEdit(text, edit)).toBe("- a\n- > > - p\n  > > - q");
});

// A list marker alone on the line right under an item's words is a setext underline to GFM, which
// then reads those words as a heading, but the box reads them as the item's paragraph and the
// marker as the empty item Tab writes there: Tab on those words moves the item with that item.
test("Tab moves an item whose words a bare marker under them underlines in GFM", () => {
  const text = "- Zero\n- Alpha\n  - ";
  const caret = text.indexOf("Al") + 2;
  const edit = listSelectionTabEdit(text, caret, caret, false);
  if (edit === undefined) throw new Error("The key was not taken");
  expect(applyEdit(text, edit)).toBe("- Zero\n  - Alpha\n    - ");
});

// `[X]` alone on its marker line asks for no task in the editor (`taskFromBox`), which holds it as
// the item's words: Tab and Shift+Tab move the item with those words, and the caret keeps its
// place in them, where a caret before them stands at their start, as the editor's caret does. GFM
// reads the words `[X]` in the moved item (`items`). `|` marks the caret before the key and after
// it.
for (const [before, outdent, after, items] of [
  [
    "- Alpha\n|- [X] ",
    false,
    "- Alpha\n  - |[X] ",
    [
      ["Alpha", null, 1, null],
      ["[X]", "Alpha", 2, null],
    ],
  ],
  [
    "- Alpha\n- [|X] ",
    false,
    "- Alpha\n  - [|X] ",
    [
      ["Alpha", null, 1, null],
      ["[X]", "Alpha", 2, null],
    ],
  ],
  [
    "- Alpha\n  - |[X] ",
    true,
    "- Alpha\n- |[X] ",
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  - [X]| ",
    true,
    "- Alpha\n- [X]| ",
    [
      ["Alpha", null, 1, null],
      ["[X]", null, 1, null],
    ],
  ],
  [
    "- [x] One\n  - [|X]",
    true,
    "- [x] One\n- [|X]",
    [
      ["One", null, 1, true],
      ["[X]", null, 1, null],
    ],
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} moves an item whose words are an uppercase box alone with its caret in them: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("|");
    const text = before.replace("|", "");
    const edit = listTabEdit(text, caret, outdent);
    if (edit === undefined) throw new Error("No list edit");
    const moved = applyEdit(text, edit);
    expect(moved).toBe(after.replace("|", ""));
    expect(edit.map(caret)).toBe(after.indexOf("|"));
    expect(gfmItems(moved)).toEqual(items);
  });
}
