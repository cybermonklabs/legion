/**
 * Tab and Shift+Tab beside an item's blocks that hold no list item line: a table, a heading, a
 * quote or code, where the keys are the browser's own; a reference definition and a list in a
 * quote on an item's marker line, which they move; and the key that changes nothing where the text
 * it would write reads a block otherwise.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  gfmTree,
  type MarkdownNode,
  tablesTree,
} from "../../__tests__/markdown-list-items";
import { changesNothing } from "./textarea-list-edits";
import { applyEdit, expectMarked, markedBox } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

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
  ["Shift+Tab", "-   a\n    - b|\n\n  p"],
  ["Shift+Tab", "-   a\n    - |b\n    - c|\n  - d"],
  ["Shift+Tab", "-   a\n    - |b\n  - c\n    - d|"],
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
  // An item written after an empty item and a blank line goes into that item on Tab
  // (`textarea-list-tab-empty-items.test.ts`), but a paragraph after the list at or past the empty
  // item's content column would then go on with it, for a caret and for a selection.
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

// A lifted item takes the marker of the list it joins, so where that marker is as wide as the
// parent's, a later item of that list stays beside the lifted item, and the key moves it. `|`
// marks the caret, or the selection's ends, before and after the key.
for (const [key, before, after] of [
  ["Shift+Tab", "10. a\n    1. b|\n   11. c", "10. a\n11. b|\n   11. c"],
  ["Shift+Tab", "10. a\n    1. |b\n   11. c\n       1. d|", "10. a\n11. |b\n   11. c\n   12. d|"],
] as const) {
  test(`${key} moves an item whose lifted marker leaves the later item where it read: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before);
    const { selectionEnd, selectionStart, value } = field;
    const edit = listSelectionTabEdit(value, selectionStart, selectionEnd, key === "Shift+Tab");
    if (edit === undefined) throw new Error("The key was not taken");
    field.value = applyEdit(value, edit);
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd));
    expectMarked(field, after);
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
  const root = tablesTree(markdown);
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
