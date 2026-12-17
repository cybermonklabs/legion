import { expect, test } from "bun:test";
import {
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
} from "../../__tests__/markdown-list-items";
import { pressedNewline, typeZed } from "./textarea-list-fixture";

// Enter before an empty task's later paragraph creates an unchecked task above it. The caret
// stays after the kept box, but moving up and typing into the new item must still make a task.
// Loading the empty box through Markdown loses the editor's task state, so these rows also hold
// the new item's visible checkbox after typing rather than comparing only stored empty markers.
for (const [family, before, at, parent, depth, checked] of [
  [
    "blank box after another task",
    "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n\n    more\n- [x] Bravo",
    25,
    "Zero",
    2,
    "[x]",
  ],
  ["checked box without padding", "- [x]\n\n  more", 5, null, 1, "[x]"],
  ["unchecked box without padding", "- [ ]\n\n  more", 0, null, 1, "[ ]"],
  [
    "nested checked box without padding",
    "- [ ] Zero\n  - [x]\n\n    more\n- [ ] Bravo",
    18,
    "Zero",
    2,
    "[x]",
  ],
  ["quoted checked box without padding", "> - [x]\n>\n>   more", 7, null, 1, "[x]"],
] as const) {
  test(`the newline key above a kept task box leaves an unchecked task to type into: ${family}`, () => {
    const result = pressedNewline(before, at);
    const keptLine = result.text.lastIndexOf("\n", result.caret - 1) + 1;
    const newItemEnd = keptLine - 1;
    const typed = typeZed(result.text, newItemEnd);
    const items = gfmItems(typed);

    expect(items.find(([words]) => words === "Zed")).toEqual(["Zed", parent, depth, false]);
    const kept = firstItem(gfmTree(typed), (item) => itemWords(item) === checked);
    expect(blockWords(kept)).toEqual([checked, "more"]);
    expect(result.text.slice(keptLine, result.caret)).toMatch(/- \[[ x]\][ \t]+$/);
    expect(result.text.slice(result.caret).replace(/^[\s>]+/, "")).toMatch(/^more/);
  });
}

// A task's box that ends its marker line before the item's words on the next line is kept too:
// Enter on that line or at the start of those words writes a new unchecked empty task above the
// item, whose lines stay as they were, and the caret ends at the start of its words (the nested
// row is in `textarea-list-newline-empty-line.test.ts`). `|` marks the caret after the key.
for (const [before, carets, after, items, typed] of [
  [
    "- z\n- [ ]\n  more",
    [4, 5, 9, 12],
    "- z\n- [ ] \n- [ ]\n  |more",
    [
      ["z", null, 1, null],
      ["[ ]", null, 1, null],
      ["more", null, 1, false],
    ],
    [
      ["z", null, 1, null],
      ["[ ]", null, 1, null],
      ["Zedmore", null, 1, false],
    ],
  ],
  [
    "9. [ ]\n   more\n   even",
    [0, 7],
    "9. [ ] \n10. [ ]\n    |more\n    even",
    [
      ["[ ]", null, 1, null],
      ["more\neven", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zedmore\neven", null, 1, false],
    ],
  ],
  [
    "> - [ ]\n>   more",
    [2, 7],
    "> - [ ] \n> - [ ]\n>   |more",
    [
      ["[ ]", null, 1, null],
      ["more", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zedmore", null, 1, false],
    ],
  ],
] as const) {
  for (const at of carets) {
    test(`the newline key before a box that ends its marker line keeps the item under a new empty task: ${JSON.stringify(before)} at ${at}`, () => {
      const caret = after.indexOf("|");
      const text = after.replace("|", "");
      expect(pressedNewline(before, at)).toEqual({ caret, text });
      expect(gfmItems(text)).toEqual(items);
      expect(gfmItems(typeZed(text, caret))).toEqual(typed);
    });
  }
}

// The editor holds no place inside a link with no words, nor right after it: where such a link
// opens a checked task's words, each of those carets stands at the start of the words, and the key
// puts a new empty task above the task, which keeps its box with its words. `|` marks the caret
// after the key.
for (const [before, carets, after] of [
  ["- [x] [](u)b c", [8, 9, 10, 11], "- [ ] \n- [x] |[](u)b c"],
  ["- [x] [](u) b", [8, 9, 10, 11], "- [ ] \n- [x] |[](u) b"],
  ["- [x] [](u)b", [8, 9, 10, 11], "- [ ] \n- [x] |[](u)b"],
  ["- [x] **[](u)b** c", [10, 11, 12, 13], "- [ ] \n- [x] **|[](u)b** c"],
  ["- [x] []()<div> y", [8, 9, 10], "- [ ] \n- [x] |[]()<div> y"],
] as const) {
  for (const at of carets) {
    test(`the newline key in or after a link with no words that opens a task's words keeps the task: ${JSON.stringify(before)} at ${at}`, () => {
      const text = after.replace("|", "");
      expect(pressedNewline(before, at)).toEqual({ caret: after.indexOf("|"), text });
      expect(gfmItems(text).at(-1)?.[3]).toBe(true);
    });
  }
}

// GFM reads a task's box on the line after a marker that nothing follows, right at the item's
// content column, as the item's box, and so does the editor. Before the words, the box included,
// the key puts a new empty task above, with the task's box and words on its new marker line, as
// the editor writes a task; inside or at the end of the words, the new item takes an unchecked
// box, as it does after a box on the marker line. `|` marks the caret after the key; `states` are
// the task states GFM reads after it.
for (const [before, carets, after, states] of [
  ["-\n  [ ] q", [0, 1, 2, 3, 4, 5, 6, 7, 8], "- [ ] \n- [ ] |q", [null, false]],
  ["1.\n   [X] q", [0, 1, 2, 3, 4, 5, 6, 7, 8, 9], "1. [ ] \n2. [X] |q", [null, true]],
  ["> -\n>   [x] q", [0, 3, 8, 11], "> - [ ] \n> - [x] |q", [null, true]],
  ["-\n  [ ] q", [9], "-\n  [ ] q\n- [ ] |", [false, null]],
  ["-\n  [x] q r", [10], "-\n  [x] q \n- [ ] |r", [true, false]],
] as const) {
  for (const at of carets) {
    test(`the newline key keeps a task whose box opens the line after a bare marker: ${JSON.stringify(before)} at ${at}`, () => {
      const text = after.replace("|", "");
      expect(pressedNewline(before, at)).toEqual({ caret: after.indexOf("|"), text });
      expect(gfmItems(text).map((item) => item[3])).toEqual([...states]);
    });
  }
}

// So it does where that box ends its line and the words open on the next: before the words, on the
// marker line, on the box's line or in the next line's indent, the key puts a new empty task above,
// with the task's box on its new marker line, and the caret ends at the start of the words, as at
// a box that ends its marker line; at the end of the words, the new item takes an unchecked box.
// `|` marks the caret after the key; `states` are the task states GFM reads after it.
for (const [before, carets, after, states] of [
  ["-\n  [ ]\n  q", [0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10], "- [ ] \n- [ ]\n  |q", [null, false]],
  ["-\n  [x]\n  q", [0, 4, 7, 10], "- [ ] \n- [x]\n  |q", [null, true]],
  ["1.\n   [X]\n   q", [0, 2, 6, 9, 13], "1. [ ] \n2. [X]\n   |q", [null, true]],
  ["> -\n>   [ ]\n>   q", [2, 3, 8, 11, 16], "> - [ ] \n> - [ ]\n>   |q", [null, false]],
  [
    "- z\n-\n  [ ]\n  q\n- y",
    [4, 10, 14],
    "- z\n- [ ] \n- [ ]\n  |q\n- y",
    [null, null, false, null],
  ],
  ["-\n  [ ]  \n  q", [0, 6, 8], "- [ ] \n- [ ]  \n  |q", [null, false]],
  ["-\n  [ ]\n  q", [11], "-\n  [ ]\n  q\n- [ ] |", [false, null]],
  ["-\n  [ ]\n  q r", [12], "-\n  [ ]\n  q \n- [ ] |r", [false, false]],
] as const) {
  for (const at of carets) {
    test(`the newline key keeps a task whose box alone opens the line after a bare marker: ${JSON.stringify(before)} at ${at}`, () => {
      const text = after.replace("|", "");
      expect(pressedNewline(before, at)).toEqual({ caret: after.indexOf("|"), text });
      expect(gfmItems(text).map((item) => item[3])).toEqual([...states]);
    });
  }
}

// In a footnote's definition, which GFM without footnotes reads as no list, the key writes the same
// lines, past the definition's four columns.
for (const at of [9, 14, 20, 23, 31]) {
  test(`the newline key keeps a task whose box alone opens the line after a bare marker in a definition: at ${at}`, () => {
    const after = "[^1]: a\n\n    - [ ] \n    - [ ]\n      |q";
    expect(pressedNewline("[^1]: a\n\n    -\n      [ ]\n      q", at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}
