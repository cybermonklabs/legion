/**
 * The newline key on an empty item: at the first level it ends the list, on the last item of a
 * sublist that holds nothing it moves the item out, in the middle of a sublist it leaves a
 * paragraph of the parent, and on a blank marker line of an item that holds more it splits the
 * item. Where the text it would write reads another block otherwise, or the parent of an empty
 * last item holds blocks after its sublist, it changes nothing.
 */

import { expect, test } from "bun:test";

import {
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  type MarkdownNode,
} from "../../__tests__/markdown-list-items";
import { pressedNewline, pressNewline, typeZed } from "./textarea-list-fixture";

/** The blocks GFM reads in the first list item of `markdown`, in order: each paragraph as its
 *  words, a task's box not among them, and each other block as its type. */
function firstItemBlocks(markdown: string): readonly string[] {
  return blockWords(firstItem(gfmTree(markdown)));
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

for (const [name, before, at, caret, items] of [
  // The task reader assigns the later `[x]` paragraph to Zero too; its pre-key state is checked.
  [
    "backticks after a checked task's box",
    "* [ ] Zero\n  * [ ] Alpha\n  *\n  [x]   ```\n    x\n    ```\n*\n* [x] ZedBravo\n",
    55,
    62,
    [
      ["Zero", null, 1, true],
      ["Alpha", "Zero", 2, false],
      ["", "Zero", 2, null],
      ["ZedBravo", null, 1, true],
    ],
  ],
  [
    "backticks",
    "- Zero\n  ```\n-\n- Bravo\n",
    13,
    20,
    [
      ["Zero", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "tildes",
    "- Zero\n  ~~~~lang\n-\n- Bravo\n",
    18,
    26,
    [
      ["Zero", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key closes an open fenced-code boundary before ending the list: ${name}`, () => {
    const result = pressedNewline(before, at);
    expect(result.caret).toBe(caret);
    expect(result.text.slice(0, at)).toBe(before.slice(0, at));
    expect(gfmItems(result.text)).toEqual(items);
    const typed = typeZed(result.text, result.caret);
    expect(gfmItems(typed)).toEqual(items);
    for (const text of [result.text, typed]) {
      const blocks = gfmTree(text).children ?? [];
      const zero = firstItem(blocks[0] as MarkdownNode);
      expect(zero?.children?.find((block) => block.type === "code")?.value).toBe("");
      if (text === result.text) {
        expect(blocks.map((block) => block.type)).toEqual(["list"]);
      } else {
        expect(blocks.map((block) => block.type)).toEqual(["list", "paragraph", "list"]);
        expect(blocks[1]?.children?.[0]?.value).toBe("Zed");
      }
    }
  });
}

// A fence that a footnote's definition in the item before holds, directly or in an item of the
// definition's list, closes at the content column of its own holder, past the definition's four
// columns, as the editor writes it.
for (const [before, after] of [
  [
    "- a\n  [^1]: x\n\n      ```\n      code\n- ",
    "- a\n  [^1]: x\n\n      ```\n      code\n      ```\n\n",
  ],
  ["- a\n  [^1]: ```\n      code\n- ", "- a\n  [^1]: ```\n      code\n      ```\n\n"],
  [
    "- a\n  [^1]: - b\n\n        ```\n        code\n- ",
    "- a\n  [^1]: - b\n\n        ```\n        code\n        ```\n\n",
  ],
] as const) {
  test(`the newline key closes an open fence a footnote's definition holds before ending the list: ${JSON.stringify(before)}`, () => {
    expect(pressedNewline(before, before.length)).toEqual({ caret: after.length, text: after });
  });
}

// The fence closes at its holder's content column wherever the item that leaves it open stands
// right before the empty item's line: in another list before the empty item's own, in the item
// before it in a sublist, and inside a definition's list, also where a blank line follows; and at a
// definition's four columns where the definition holds the fence itself, on its first line or
// under it, at the top level, in a quote or in an item. The editor's Enter there keeps the code as
// it was and writes its closing fence, and the blank lines the key puts in stay out of the code.
for (const [before, caret, after, at] of [
  ["1. y\n   ```\n* \n* x", 14, "1. y\n   ```\n   ```\n\n\n\n* x", 20],
  ["- y\n  ```\n* \n* x", 12, "- y\n  ```\n  ```\n\n\n\n* x", 17],
  ["- y\n  ```\n1. \n2. x", 13, "- y\n  ```\n  ```\n\n\n\n2. x", 17],
  ["- y\n  ```\n* \n\n* x", 12, "- y\n  ```\n  ```\n\n\n\n* x", 17],
  ["- a\n  - y\n    ```\n  - \n  - x", 22, "- a\n  - y\n    ```\n    ```\n\n  \n\n  - x", 29],
  ["- a\n  - y\n    ```\n  * \n  * x", 22, "- a\n  - y\n    ```\n    ```\n\n  \n\n  * x", 29],
  [
    "[^1]: - y\n      ```\n    * \n    * x",
    26,
    "[^1]: - y\n      ```\n      ```\n\n    \n\n    * x",
    35,
  ],
  [
    "    + x[^1]\n  1. <b>t</b> y\n     :::n\n     ```\n  * \n* x[^1]\n  ```",
    47,
    "    + x[^1]\n  1. <b>t</b> y\n     :::n\n     ```\n     ```\n\n\n\n* x[^1]\n  ```",
    57,
  ],
  ["[^1]: ```\n- \n- x", 10, "[^1]: ```\n    ```\n\n\n\n- x", 19],
  ["[^1]: ~~~\n- \n- x", 10, "[^1]: ~~~\n    ~~~\n\n\n\n- x", 19],
  ["[^1]: ```\n1. \n2. x", 11, "[^1]: ```\n    ```\n\n\n\n2. x", 19],
  ["[^1]: y\n    ```\n- \n- x", 18, "[^1]: y\n    ```\n    ```\n\n\n\n- x", 25],
  ["> [^1]: ```\n> - \n> - x", 14, "> [^1]: ```\n>     ```\n>\n> \n>\n> - x", 26],
  [
    "- P\n  [^1]: y\n      ```\n  - \n  - x",
    24,
    "- P\n  [^1]: y\n      ```\n      ```\n\n  \n\n  - x",
    37,
  ],
] as const) {
  test(`the newline key closes an open fence before an empty item wherever its holder stands: ${JSON.stringify(before)}`, () => {
    expect(pressedNewline(before, caret)).toEqual({ caret: at, text: after });
  });
}

// Where the empty item opens a quote right after a list, its quote's first line, the key ends the
// quote's list as above, a task's box and all: the quoted blank line it puts before that line
// opens the same quote, which keeps the line and stays after the list. So it is in quotes nested
// on the line and before a later item of the quote's list. The caret stays on the emptied line,
// where `Zed` typed is the words of the innermost quote (`quoted`), and GFM reads the same items
// after the key and after the typing.
for (const [before, at, after, caret, items, quoted] of [
  ["- Alpha\n> - ", 12, "- Alpha\n>\n> ", 12, [["Alpha", null, 1, null]], ["Zed"]],
  ["- Alpha\n> > - ", 14, "- Alpha\n> >\n> > ", 16, [["Alpha", null, 1, null]], ["Zed"]],
  ["- Alpha\n> - [ ] ", 16, "- Alpha\n>\n> ", 12, [["Alpha", null, 1, null]], ["Zed"]],
  [
    "- Alpha\n> - \n> - Bravo",
    12,
    "- Alpha\n>\n> \n>\n> - Bravo",
    12,
    [
      ["Alpha", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    ["Zed", "list"],
  ],
] as const) {
  test(`the newline key on an empty item that opens a quote keeps the quote: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    const zed = typeZed(after, caret);
    expect(gfmItems(zed)).toEqual(items);
    let quote = gfmTree(zed).children?.find((block) => block.type === "blockquote");
    while (quote?.children?.[0]?.type === "blockquote") quote = quote.children[0];
    const words: readonly string[] = blockWords(quote);
    expect(words).toEqual(quoted);
  });
}

// On an empty last item of a sublist, the newline key moves the item out one level, wherever the
// caret stands on the line, as Shift+Tab moves it and as the editor's Enter does: it becomes the
// next item of its parent's list, with the number Shift+Tab gives it. A bare marker gets the
// space after it that typing into the item needs. An empty task stays a task, with an unchecked
// box, as the editor leaves it, and a box with no space after it gets one, so the words typed
// there are the task's. A new empty item that Tab nested under its parent's words is a list item
// too, though CommonMark reads it as more of those words, whichever marker that line holds, as `+`
// under a `-` item, and an empty item under it stands in it and moves out of it beside it, though
// GFM reads a line of one `-` there as the underline of the words above. The caret ends at the end
// of the moved marker line, so the words typed next go into the moved item.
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
    "1. Parent\n2. ",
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
    "1. One\n2. ",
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
  [
    "- Alpha\n  +\n- Charlie",
    11,
    "- Alpha\n- \n- Charlie",
    10,
    [
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  -\n    - ",
    18,
    "- Alpha\n\n  -\n  - ",
    17,
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "Alpha", 2, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["Zed", "Alpha", 2, null],
    ],
  ],
] as const) {
  test(`the newline key moves an empty last item of a sublist out: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
    expect(gfmItems(typeZed(after, caret))).toEqual(typed);
  });
}

// Where the parent of an empty last item of a sublist, one that holds nothing, holds blocks after
// that sublist, such as a paragraph, code, a quote, a rule or another list, the newline key
// changes nothing, wherever the caret stands on the line: the editor's Enter lifts the item and
// puts those blocks in a new item after it, whose marker would go on a line of those blocks, and
// the key changes no line but the empty item's own and the blank lines around it. So it is where
// the empty item comes after other items of its sublist, under a task, in a quote, in a numbered
// list, where the empty item's marker follows its parent's on their line and in a sublist deeper
// down. The text and the caret stay, as Tab and Shift+Tab leave them where they move nothing.
for (const [before, carets] of [
  ["- p\n  - \n\n  para", [8]],
  ["- p\n  -\n\n   * c\n\n    para", [7]],
  ["- Alpha\n- Echo\n\n    - \n\n  Para\n- Charlie", [16, 22]],
  ["> - Alpha\n> - Echo\n>\n>     - \n>\n>   Para\n> - Charlie", [29]],
  ["1. Alpha\n2. Echo\n\n   1. \n\n   Para\n3. Charlie", [24]],
  ["- [x] Alpha\n- [x] Echo\n\n    - \n\n  Para\n- [x] Charlie", [30]],
  ["- [ ] Alpha\n- [ ] Echo\n\n    - [ ] \n\n  Para\n- [ ] Charlie", [34]],
  ["- Alpha\n- Echo\n\n    - \n\n  ```\n  code\n  ```\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n  ---\n- Charlie", [22]],
  ["* Alpha\n* Echo\n\n    * \n\n  ***\n* Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n  1. Other\n- Charlie", [22]],
  ["- Alpha\n  - Echo\n\n      - \n\n    Para\n  - Charlie\n- Delta", [26]],
  ["1. Alpha\n2. Echo\n\n   - \n\n   Para\n3. Charlie", [23]],
  ["- Alpha\n- Echo\n\n    - \n\n  Para\n\n  More\n- Charlie", [22]],
  ["- [x]Alpha\n- [x]Echo\n\n    - \n\n  Para\n- Charlie", [28]],
  ["- Alpha\n- - \n\n  Para\n- Charlie", [12]],
  ["- Alpha\n- Echo\n\n    1. \n\n  Para\n- Charlie", [23]],
  ["- Alpha\n- [X]\n  Echo\n\n    - \n\n  Para\n- Charlie", [28]],
  ["- Alpha\n- [x]\n  Echo\n\n    - \n\n  Para\n- Charlie", [28]],
  ["- Alpha\n- [X]\n\n    - \n\n  Para\n- Charlie", [21]],
  ["- Alpha\n- Echo\n\n    - \n\n      code\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n   ```\n    code\n   ```\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n    ```\n      code\n    ```\n\n  After\n- Charlie", [22]],
  ["- Alpha\n- Echo\n\n    - \n\n   > Quote\n   > more\n\n  After\n- Charlie", [22]],
  ["- Zero\n  - Alpha\n  - \n\n    more\n- Bravo", [17, 20, 21]],
  ["* Zero\n  * Alpha\n  * \n\n    more\n* Bravo", [21]],
  ["+ Zero\n  + Alpha\n  + \n\n    more\n+ Bravo", [21]],
  ["1. Zero\n   1. Alpha\n   2. \n\n      more\n2. Bravo", [20, 24, 26]],
  ["1) Zero\n   1) Alpha\n   2) \n\n      more\n2) Bravo", [26]],
  ["- Zero\n  - Alpha\n  - \n  more\n- Bravo", [21]],
  ["- Zero\n  - Alpha\n  - \n\n  1. one\n- Bravo", [21]],
  ["> - Zero\n>   - Alpha\n>   - \n>\n>     more\n> - Bravo", [27]],
  ["- [x] Zero\n  - [ ] Alpha\n  - [ ] \n\n  more\n- [x] Bravo", [33]],
  ["- Zero\n  - Alpha\n    - Kid\n    - \n\n      more\n- Bravo", [33]],
  ["- Alpha\n- Echo\n\n    - Kid\n    - \n\n  Para\n- Charlie", [32]],
  ["- a\n  - b\n  - \n\n    ```\n    x\n    ```", [14]],
  ["- a\n  - b\n  - \n\n    ~~~\n    x\n    ~~~", [14]],
  ["-   a\n    - b\n    - \n\n      ```\n      x\n      ```", [20]],
  ["- a\n  - b\n  - \n\n    * c\n\n    d", [14]],
  ["- a\n  - b\n  - \n\n    + y\n\n    d", [14]],
  ["-   a\n    - b\n    - \n\n      * c\n\n      d", [20]],
  ["- a\n  - b\n  - \n\n    ```\n  x\n    ```", [14]],
  ["> - a\n>   - b\n>   - \n>\n>     ```\n>   x\n>     ```", [20]],
  ["1. a\n   1. b\n   2. \n\n      ```\n   x\n      ```", [19]],
  ["- a\n  - b\n  - \n\n    * c\n  * d", [14]],
  ["- a\n  - b\n  - \n\n    * c\n  * d\n\n    dd", [14]],
  ["- a\n  - b\n  - \n\n    > q\n  > r", [14]],
  ["- a\n\n  - \n\n    * c\n  * d\n\n    dd", [9]],
  ["- a\n  - b\n  - \n\n    ```\n      ```\n    ```", [14]],
  ["- P\n  - Alpha\n  - \n\n      code", [16, 18]],
  ["- Zero\n  - Alpha\n  - \n\n      code\n- Bravo", [21]],
  ["- Z\n  - P\n    - Alpha\n    - \n\n        code", [26, 28]],
  ["> - P\n>   - Alpha\n>   - \n>\n>       code", [22, 24]],
  ["-   P\n    - a\n    -\n\n    para\n  - Q", [14, 19]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty last item changes nothing where its parent holds blocks after its list: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
    });
  }
}

// On an empty item whose marker another item's marker comes before on its line, through a quote
// that item opens there, as in `- > - `, the line is that item's marker line, so the newline key
// removes only the empty item's marker, as on the line `- - `: the quote stays in the outer item,
// with a later line of the quote and its items, as the editor leaves the emptied line a paragraph
// of the quote, and adds no item to the outer list. So it does in a numbered list, in quotes
// nested on the line and in a quote's list. The caret ends where the marker was, where `Zed` typed
// is the words of the innermost quote (`quoted`), as in the editor. GFM reads the editor's items
// after the key (`items`). `|` marks the caret, before the key and after it.
function quotedWords(markdown: string): readonly string[] {
  let quote = firstItem(gfmTree(markdown), (item) => item.children?.[0]?.type === "blockquote")
    ?.children?.[0];
  while (quote?.children?.[0]?.type === "blockquote") quote = quote.children[0];
  return blockWords(quote);
}
for (const [before, after, items, quoted] of [
  [
    "- a\n- > -|",
    "- a\n- > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
  [
    "- > -|\n  > - b",
    "- > |\n  > - b",
    [
      ["", null, 1, null],
      ["b", "", 2, null],
    ],
    ["Zed", "list"],
  ],
  [
    "1. a\n2. > -|",
    "1. a\n2. > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
  [
    "- a\n- > > -|",
    "- a\n- > > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
  [
    "> - a\n> - > -|",
    "> - a\n> - > |",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
    ],
    ["Zed"],
  ],
] as const) {
  test(`the newline key on an empty item in a quote on another item's marker line removes only its marker: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    const zed = typeZed(text, caret);
    expect(gfmItems(zed)).toEqual(items);
    expect(quotedWords(zed)).toEqual(quoted);
  });
}

// The newline key on an empty item changes only that item's line and puts blank lines around it:
// it moves no later line to keep its place. Where no form of the text it would write keeps every
// later block where it stood, the one contract changes nothing (`checkedNewline`), wherever the
// caret stands on the line: the text and the caret stay. The list's end at the
// first level, and the marker's removal from an empty item of a sublist with an item after it,
// would leave a later block that the empty item kept apart, as a blank line after its marker line
// ends it, at or past the content column of the item before it, which would take it in: indented
// code, which the editor writes fenced, a paragraph, a list of another kind, and a later item of
// the list written that far in, with a paragraph after the list. The move of an empty last item
// out of a sublist would put it right before a later item of its parent's list written at or past
// its new content column, which it would take in. So it is in bullet and numbered lists, in a
// quote, in a sublist deeper down and where the parent's marker follows another on its line, with
// nothing or a blank line above it, and right under words, where a blank line keeps the outer
// marker left alone from going on with them as a lazy line or underlining them as a heading: in
// each, the blank line after the emptied line puts the inner item's later siblings outside it.
for (const [before, carets] of [
  ["- Alpha\n- \n\n      code", [8, 10]],
  ["- Zero\n- \n\n      code\n- Bravo", [9]],
  ["1. Alpha\n2. \n\n       code", [9, 12]],
  ["> - Alpha\n> - \n>\n>       code", [12, 14]],
  ["- Zero\n- \n\n  more\n- Bravo", [7, 8, 9]],
  ["- Zero\n  - Kid\n- \n\n  more\n- Bravo", [15, 16, 17]],
  ["> - Zero\n> - \n>\n>   more\n> - Bravo", [13]],
  ["- a\n-\n\n  +    l\n\n   para", [4, 5]],
  ["- Alpha\n-\n\n  - Bravo\n\n  Para", [8, 9]],
  ["- Alpha\n-\n\n   - Bravo\n\n   Para", [8, 9]],
  ["1. Alpha\n2.\n\n   3. Bravo\n\n   Para", [9, 11]],
  ["> - Alpha\n> -\n>\n>   - Bravo\n>\n>   Para", [10, 12, 13]],
  ["- P\n  - Alpha\n  -\n\n    - Bravo\n\n    Para", [14, 16, 17]],
  ["- P\n  - Alpha\n  -\n\n     - Bravo\n\n     Para", [17]],
  ["1. P\n   1. Alpha\n   2.\n\n      3. Bravo\n\n      Para", [17, 22]],
  ["- Z\n  - P\n    - Alpha\n    -\n\n      - Bravo\n\n      Para", [27]],
  ["> - P\n>   - Alpha\n>   -\n>\n>     - Bravo\n>\n>     Para", [18, 23]],
  ["- - P\n    - Alpha\n    -\n\n      - Bravo\n\n      Para", [18, 23]],
  ["1. 1. P\n      1. Alpha\n      2.\n\n         3. Bravo\n\n         Para", [23, 31]],
  ["> - - P\n>     - Alpha\n>     -\n>\n>       - Bravo\n>\n>       Para", [22, 29]],
  ["-   P\n    - a\n    -\n  - Q", [14, 19]],
  ["> -   P\n>     - a\n>     -\n>   - Q", [18, 25]],
  ["b\n* + [ ] \n  + [x] b", [6, 10]],
  ["| a |\n- + [ ] \n  + [x] b", [10, 14]],
  ["* + [ ] \n  + [x] b", [4, 8]],
  ["b\n\n* + [ ] \n  + [x] b", [7]],
  ["- ```\n- \n\n  - \n  ```\n- Charlie", [6, 7, 8]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item changes nothing where the text it would write reads another block otherwise: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
    });
  }
}

// Right after an HTML block of kinds 1 to 5 that stays open there, a script, pre, style or
// textarea tag, a comment, a processing instruction, a declaration or CDATA, only the empty item's
// marker ends the block: the blank lines or the line the key would leave there would join it. So
// the key changes nothing there, as a change on an empty item alters no block it does not move,
// also where it would lift the item out of a sublist: at the top level, in an item, in an item's
// quote and in a definition, for a bullet, a number and a task, also at the list's end and for an
// empty task in a definition, which the box's reading ends past its marker line. A quote's `>` on
// a later line of the block ends no declaration, and `]]]>` ends no CDATA: micromark reads the
// `]` before `>` in pairs.
for (const [before, carets] of [
  ["- y\n  <!--\n- \n- x", [11, 13]],
  ["- y\n  <pre>\n- \n- x", [12]],
  ["- y\n  <script>\n- \n- x", [15]],
  ["- y\n  <style>\n- \n- x", [14]],
  ["- y\n  <textarea>\n- \n- x", [17]],
  ["- y\n  <?php\n- \n- x", [12]],
  ["- y\n  <!DOCTYPE\n- \n- x", [16]],
  ["- y\n  <![CDATA[\n- \n- x", [16]],
  ["- y\n  > <!--\n- \n- x", [13]],
  ["[^1]: <!--\n- \n- x", [11]],
  ["[^1]: - y\n      <!--\n    - \n    - x", [26]],
  ["- P\n  - y\n    <!--\n  - \n  - x", [21]],
  ["- a\n  - y\n    <!--\n  - \n  - x", [19, 23]],
  ["- a\n  - y\n    <!--\n  - ", [23]],
  ["- a\n  - y\n    <style>\n  - ", [24]],
  ["> - a\n>   - y\n>     <textarea>\n>   - ", [37]],
  ["- y\n  <!--\n- [ ] \n- [ ] x", [11]],
  ["1. y\n   <!--\n2. \n3. x", [13]],
  ["- y\n  <!--\n- ", [11]],
  ["> - y\n>   <!DOCTYPE\n> \n> - \n> - x", [25]],
  ["> - y\n>   <!--\n>   z\n> - \n> - x", [23]],
  ["- y\n  <![CDATA[ ]]]>\n- \n- x", [22]],
  ["[^9]: * <!--\n    * [x] \n    - x", [13, 18, 23]],
  ["[^9]: - y\n      <!--\n    - [ ] \n    - x", [21, 28, 31]],
  ["[^9]: - y\n      <pre>\n    - [ ] \n    - x", [28]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item changes nothing right after an open HTML block: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
    });
  }
}

// An HTML block that its end condition closes, on its own line or a later one, also past a
// quote's `>`, or where that condition shares characters with the block's opening, as in `<!-->`,
// `<!--->` and `<?>`, or that a blank line ends, as a `<div>`, stays out of the blank lines the key
// puts in, and the key lifts or removes the empty item after it.
for (const [before, at, after, caret] of [
  ["- y\n  <!-- x -->\n- \n- x", 17, "- y\n  <!-- x -->\n\n\n\n- x", 18],
  ["- y\n  <!--\n  -->\n- \n- x", 17, "- y\n  <!--\n  -->\n\n\n\n- x", 18],
  ["- y\n  <!DOCTYPE html>\n- \n- x", 22, "- y\n  <!DOCTYPE html>\n\n\n\n- x", 23],
  [
    "> - y\n>   <!--\n>   z -->\n> - \n> - x",
    27,
    "> - y\n>   <!--\n>   z -->\n>\n> \n>\n> - x",
    29,
  ],
  ["- y\n  <div>\n- \n- x", 12, "- y\n  <div>\n\n\n\n- x", 13],
  ["- y\n  <!-->\n  - ", 16, "- y\n  <!-->\n- ", 14],
  ["- y\n  <!-->\n- \n- x", 14, "- y\n  <!-->\n\n\n\n- x", 13],
  ["> - y\n>   <!-->\n> - \n> - x", 20, "> - y\n>   <!-->\n>\n> \n>\n> - x", 20],
  ["[^1]: - y\n      <!-->\n    - ", 28, "[^1]: - y\n      <!-->\n\n    ", 27],
  ["- y\n  <!--->\n  - ", 17, "- y\n  <!--->\n- ", 15],
  ["- y\n  <!--->\n- \n- x", 15, "- y\n  <!--->\n\n\n\n- x", 14],
  ["> - y\n>   <!--->\n> - \n> - x", 21, "> - y\n>   <!--->\n>\n> \n>\n> - x", 21],
  ["[^1]: - y\n      <!--->\n    - ", 29, "[^1]: - y\n      <!--->\n\n    ", 28],
  ["- y\n  <?>\n  - ", 14, "- y\n  <?>\n- ", 12],
  ["- y\n  <?>\n- \n- x", 12, "- y\n  <?>\n\n\n\n- x", 11],
  ["> - y\n>   <?>\n> - \n> - x", 18, "> - y\n>   <?>\n>\n> \n>\n> - x", 18],
  ["[^1]: - y\n      <?>\n    - ", 26, "[^1]: - y\n      <?>\n\n    ", 25],
] as const) {
  test(`the newline key acts on an empty item after a closed HTML block: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, at)).toEqual({ caret, text: after });
  });
}

// The newline key splits an empty item that holds a sublist: a new empty item goes right before it.
// Where the item's holder holds a block after that sublist, the new empty item can take that block
// in or change it, and Dispatch can read the split item otherwise. Where no form keeps every later
// block, the key changes nothing, with the caret before the item's marker or right after it. So it
// is on a line of two markers, in a quote, before a sublist indented with a tab, and where the
// split would leave a later item standing nowhere.
for (const [before, carets] of [
  [`- a\n${"  - - \n    - -\n  b\n".repeat(3)}- end 6e8fa488-7688-4771-8a75-3619e04f53a8`, [6, 8]],
  [
    `- - a\n${"  - - \n    - -\n  b\n".repeat(3)}- end fc883bbc-ce91-4af5-a68f-b83e94f8ac65`,
    [27, 29],
  ],
  [
    `- - a\n${"  - - \n    - -\n  a\n  a\n      -\n".repeat(3)}- end 8ae57144-c018-4a7c-af0e-454ec738a79b`,
    [39, 41],
  ],
  [`- a\n${"  - - \n\t- 1.\n  b\n".repeat(3)}- end af65e8a2-2eae-4122-ab84-57f4761b1f0c`, [6, 8]],
  [
    `> - a\n${">   - - \n>     - -\n>   a\n>   +\n".repeat(3)}- end e560752f-a71a-4990-a968-fc2ba0a9e679`,
    [10, 12],
  ],
  ["   - a\n      - 1.\n    -\n       code\n   1)\n\t- 1.\n   1. a\n  # h", [13, 15]],
] as const) {
  for (const at of carets) {
    test(`the newline key on an empty item that holds a sublist changes nothing where no split keeps its holder's later blocks: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressNewline(before, at)).toEqual({ caret: at, text: before });
    });
  }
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

// At the first level an empty marker line can still hold a list, so removing its marker would
// discard that item's holder. The newline key splits it instead, leaving an empty item above the
// new item that takes its content.
for (const [before, after, caret, items] of [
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
