/**
 * Tab and Shift+Tab over code and HTML blocks: each line of the block, a line of only spaces or
 * tabs among them, moves with the block that holds it, and the block keeps its value.
 */

import { expect, test } from "bun:test";

import {
  blockValues,
  blockWords,
  codeValues,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
  outline,
} from "../../__tests__/markdown-list-items";
import { editMade } from "./textarea-list-edits";
import { itemDepth } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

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
    const after = editMade(before, edit);
    expect(after).toBe(expected);
    expect(edit.map(15)).toBe(17);
    expect(blockValues(after)).toEqual(values);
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
    "1. Step\n2. sub\n\n   ```py\n   def f():\n       x = 1\n       \n       return x\n   ```",
    "sub",
    "def f():\n    x = 1\n    \n    return x",
  ],
  [
    "Shift+Tab",
    "10. Alpha\n    - Bravo\n\n    ```\n    x\n        \n    ```",
    "10. Alpha\n11. Bravo\n\n    ```\n    x\n        \n    ```",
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
    "> 10. Alpha\n> 11. Bravo\n>\n>     ```\n>     x\n>         \n>     ```",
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
    "- Alpha\n- Bravo\n     \t\n  more\n\n  para\n  \t \n  ```\n  x\n      \n  ```",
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
    "1. Alpha\n2. Bravo\n   - Charlie\n\n     ```\n     x\n     \t\n     ```",
    "Bravo",
    "x\n\t",
  ],
  [
    "Shift+Tab",
    "- Alpha\n  1. Bravo\n\n  ```\n  \tx\n  ```",
    "- Alpha\n- Bravo\n\n  ```\n  \tx\n  ```",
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
      const moved = editMade(before, edit);
      expect(moved).toBe(after);
      expect(itemDepth(moved, words)).toBe(itemDepth(before, words) + (key === "Tab" ? 1 : -1));
      expect(codeValues(before)).toEqual([code]);
      expect(codeValues(moved)).toEqual([code]);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe(words);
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
  const moved = editMade(before, edit);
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
    "1. Alpha\n2. Bravo\n   - Charlie\n\n     <pre>\n     x\n         \n     </pre>",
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
      const moved = editMade(before, edit);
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
      const moved = editMade(before, edit);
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
    const moved = editMade(before, edit);
    expect(moved).toBe(after);
    expect(outline(moved)).toBe('list[item(p:"a", list[item(p:"b", html)])]');
    expect(blockValues(before)).toEqual(["\t<pre>\nx\n</pre>"]);
    expect(blockValues(moved)).toEqual(["  <pre>\nx\n</pre>"]);
    expect(moved.slice(edit.map(from), edit.map(to))).toBe("b");
  });
}
