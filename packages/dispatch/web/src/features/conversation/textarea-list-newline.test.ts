/**
 * The newline key on a list item's line, as the Proof editor's Enter acts there: at the end of
 * the line it continues the list, inside the words it splits the item, and away from a list
 * item's line it stays the browser's own: in a heading, a quote, code, a reference definition or
 * a table's row inside an item, in plain text, and past the largest list number.
 */

import { expect, test } from "bun:test";

import { gfmItems, markdownItems } from "../../__tests__/markdown-list-items";
import { applyListKey, itemDepth, pressNewline, typeZed } from "./textarea-list-fixture";
import { listNewlineEdit } from "./textarea-list-newline";

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  return pressNewline(text, caret)?.text;
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay after the new item, where they were unless the
// number grows wider or they are lazy (`textarea-list-newline-columns.test.ts`). Where an item's
// marker follows another's on one line, the words are the inner item's, and the new item is the
// next of the inner item's list. Where lines of markers alone stand right under the words the new
// item takes, a blank line goes before each, so both readings read them as empty items (form 3).
for (const [before, caret, after] of [
  ["- One", 5, "- One\n- "],
  ["* One", 5, "* One\n* "],
  ["+ One", 5, "+ One\n+ "],
  ["-   One", 7, "-   One\n- "],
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
  [
    "   - a\n    -\n      - - \n      b\n      - - \n      b\n      - - \n      b\n      - - \n      b\n- Last x",
    6,
    "   - a\n   - \n     \\-\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n- Last x",
  ],
  [
    "   - a\n    -\n      - - \n      b\n      - - \n      b\n      - - \n      b\n      - - \n      b\n- Last x",
    7,
    "   - a\n   - \\-\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n\n      - - \n      b\n- Last x",
  ],
] as const) {
  test(`the newline key continues the list: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(applyNewline(before, caret)).toBe(after);
  });
}

// CommonMark's structural blanks are spaces and tabs. A Unicode space remains words on either
// side of the caret, even when it alone ends the line or stands on a later lazy line.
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
  ...(["\u00a0", "\u3000"] as const).flatMap(
    (space) =>
      [
        [
          `- A${space}B`,
          4,
          `- A${space}\n- B`,
          7,
          [
            [`A${space}`, null, 1, null],
            ["B", null, 1, null],
          ],
          [
            [`A${space}`, null, 1, null],
            ["ZedB", null, 1, null],
          ],
        ],
        [
          `- A${space}B`,
          3,
          `- A\n- ${space}B`,
          6,
          [
            ["A", null, 1, null],
            [`${space}B`, null, 1, null],
          ],
          [
            ["A", null, 1, null],
            [`Zed${space}B`, null, 1, null],
          ],
        ],
        [
          `- A${space}`,
          3,
          `- A\n- ${space}`,
          6,
          [
            ["A", null, 1, null],
            [space, null, 1, null],
          ],
          [
            ["A", null, 1, null],
            [`Zed${space}`, null, 1, null],
          ],
        ],
      ] as const
  ),
  ...(["\u00a0", "\u3000"] as const).map(
    (space) =>
      [
        `- A\n${space}\nlazy`,
        3,
        `- A\n- \n  ${space}\n  lazy`,
        6,
        [
          ["A", null, 1, null],
          [`${space}\nlazy`, null, 1, null],
        ],
        [
          ["A", null, 1, null],
          [`Zed\n${space}\nlazy`, null, 1, null],
        ],
      ] as const
  ),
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

// A list item line is a line of the item's own paragraph only. A line that GFM reads as part of a
// heading, a quote or code inside an item is none, also where that block starts on the item's
// marker line: there the newline key is the browser's own, as outside a list, so the editor's
// stored Markdown keeps the block. That holds on every line of the block, before, inside and after
// its words, on the marker line with the caret before the marker too, for a heading written with
// `#` or underlined with `===` or `---`, a quote, fenced code and indented code, in a bullet, a
// numbered and a task list, at the first level and in a sublist, on the marker line and on a later
// line of the item, and in a quote that holds the list. `|` marks the caret.
for (const marked of [
  "- # Title |more",
  "- # Title| more",
  "- ## Plan |today",
  "1. # Heading |words",
  "- Alpha\n  - # Title |more",
  "- # |Title",
  "- # Title|",
  "- # Title| #",
  "- # a\\|",
  "|- # Title\n- Bravo",
  "- # Head|ing\n- Bravo",
  "1. ## Head|ing\n2. Bravo",
  "- Ti|tle\n  ===\n- Bravo",
  "- Ti|tle\n  ---\n- Bravo",
  "- Alpha\n  # Head|ing\n- Bravo",
  "- > a |b",
  "1. > a |b",
  "- Alpha\n  - > a |b",
  "- > a b|",
  "- > |a b",
  "- > a b|\n  > c",
  "- > a b\n  > c|",
  "- > a |- b",
  "- > quoted| words\n- Bravo",
  "- Alpha\n  > quoted| words\n- Bravo",
  "- >|\n  > b",
  "- |>\n  > b",
  "- >|\n  > - b",
  "- >|",
  "- Alpha\n  - >|\n    > - b\n- Bravo",
  "- ```js|\n  code\n  ```\n- Bravo",
  "- ```js\n  co|de\n  ```\n- Bravo",
  "- ```js\n  code\n  ```|\n- Bravo",
  "- ~~~|\n  code\n  ~~~",
  "1. ```|\n   code\n   ```",
  "- Alpha\n  - ```js|\n    code\n    ```\n- Bravo",
  "- Alpha\n  ```\n  co|de\n  ```\n- Bravo",
  "- Alpha\n\n      co|de\n- Bravo",
  "- [ ] Alpha\n  # Head|ing\n- [ ] Bravo",
  "- [x] Alpha\n  > quo|ted\n- [ ] Bravo",
  "- [ ] Alpha\n  ```\n  co|de\n  ```\n- [ ] Bravo",
  "> - # Title |more",
  "> - > a |b",
  "> - >|\n>   > > - b",
  "> - Alpha\n>   # Ti|tle",
  "> - ```|\n>   code\n>   ```",
]) {
  test(`the newline key in a heading, a quote or code inside an item is the browser's: ${JSON.stringify(marked)}`, () => {
    expect(listNewlineEdit(marked.replace("|", ""), marked.indexOf("|"))).toBeUndefined();
  });
}

// A reference definition that opens an item on its marker line is no paragraph of the item, so its
// line is no list item line for the newline key, which is the browser's own there, at the first
// level and in a sublist, though Tab and Shift+Tab move that item. `|` marks the caret.
for (const marked of [
  "|- [r]: /u\n  - b",
  "- |[r]: /u\n  - b",
  "- [r]|: /u\n  - b",
  "- [r]: /u|\n  - b",
  "- [r]: /u|\n\n  - b",
  "- a\n  - [r]: /u|\n    - b",
]) {
  test(`the newline key on a reference definition that opens an item is the browser's: ${JSON.stringify(marked)}`, () => {
    expect(listNewlineEdit(marked.replace("|", ""), marked.indexOf("|"))).toBeUndefined();
  });
}

// A row of a GFM table, its header row, its delimiter row or a body row, is no line of an item's
// words: there the newline is the browser's own, as in a table outside a list. So it is on an
// item's marker line where the table starts there, at the first level and in a nested item, after a
// paragraph of the item, in a numbered item, in a table written with no outer `|` and in a quote.
// `^` marks the caret, since `|` is a table's.
for (const marked of [
  "- Alpha\n\n  | a | b |\n  | - | - |\n  | 1^ | 2 |\n- Bravo",
  "- | a^ | b |\n  | - | - |\n  | 1 | 2 |\n- Bravo",
  "- Alpha\n  - | a^ | b |\n    | - | - |\n- Bravo",
  "1. Alpha\n\n   | a^ | b |\n   | - | - |\n2. Bravo",
  "- alpha | be^ta\n  --- | ---\n  gamma | delta",
  "- alpha | beta\n  --^- | ---\n  gamma | delta",
  "- alpha | beta\n  --- | ---\n  ga^mma | delta",
  "> - a | b\n>   -|-\n>   c^ | d",
]) {
  test(`the newline key in a table's row is the browser's: ${JSON.stringify(marked)}`, () => {
    expect(listNewlineEdit(marked.replace("^", ""), marked.indexOf("^"))).toBeUndefined();
  });
}

// Away from a list item's line the newline key is the browser's: in plain text, in code, on a
// paragraph after a list, as one the box reads after a line of markers alone that ends an item's
// words though Dispatch reads it in the item, on the lines of a heading's words in an item, on a
// number that cannot start a list inside a paragraph, and on a bare marker under a paragraph.
for (const [text, caret] of [
  ["Plain text", 10],
  ["# Heading", 9],
  ["```md\n- One", 11],
  ["    - One", 9],
  ["- One\n\nAfter", 12],
  ["- One\n  Two\n  ---", 11],
  ["- \n  Title\n  ---", 10],
  ["- \n  Title\n  ---", 16],
  ["Before\n2. Two", 13],
  ["Before\n- ", 9],
  ["   - [ ]\n\t- -\n      1)\n   b\n      code\n\t1)", 38],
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
  ["1. One", "1. One\n   1. Two\n   2. Three", "   3. ", "2. "],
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
