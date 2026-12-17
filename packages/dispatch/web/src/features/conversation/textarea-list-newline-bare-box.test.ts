/**
 * The newline key on an item that holds a sublist item whose marker nothing follows and whose words
 * open on the next line with a task's box: GFM reads that box as the item's task box only while
 * nothing follows the marker, so a line the key moves keeps that marker bare.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { pressNewline, typeMore } from "./textarea-list-fixture";

// The key moves the item's later lines as far as its new content column, as a number that gains a
// digit does, and puts a sublist whose first item cannot interrupt a paragraph on the new item's
// line (`- |-`, as the editor writes `* * [ ] c`); the bare marker it moves keeps no space after
// it, so the box below stays the task's. GFM reads the editor's items after the key (`items`) and
// after `More` typed at the caret (`typed`), its line breaks written as spaces; where the editor's
// own Markdown reads otherwise than the item it holds, as the empty item it writes before a
// numbered sublist, the typed word reads as the editor's. `|` marks the caret, before the key and
// after it.
for (const [before, after, items, typed] of [
  [
    "|9. a\n\n   -\n     [ ] c",
    "9. \n10. |a\n\n    -\n      [ ] c",
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["c", "a", 2, false],
    ],
    [
      ["", null, 1, null],
      ["Morea", null, 1, null],
      ["c", "Morea", 2, false],
    ],
  ],
  [
    "9. a|\n\n   -\n     [ ] c",
    "9. a\n\n10. |-\n      [ ] c",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["c", "", 2, false],
    ],
    [
      ["a", null, 1, null],
      ["More", null, 1, null],
      ["c", "More", 2, false],
    ],
  ],
  [
    "|9. a\n   - b\n\n     -\n       [ ] c",
    "9. \n10. |a\n    - b\n\n      -\n        [ ] c",
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["b", "a", 2, null],
      ["c", "b", 3, false],
    ],
    [
      ["", null, 1, null],
      ["Morea", null, 1, null],
      ["b", "Morea", 2, null],
      ["c", "b", 3, false],
    ],
  ],
  [
    "9. a|\n   - b\n\n     -\n       [ ] c",
    "9. a\n10. |\n    - b\n\n      -\n        [ ] c",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["b", "", 2, null],
      ["c", "b", 3, false],
    ],
    [
      ["a", null, 1, null],
      ["More", null, 1, null],
      ["b", "More", 2, null],
      ["c", "b", 3, false],
    ],
  ],
  [
    "9. a|\n   b\n\n   -\n     [ ] c",
    "9. a\n10. |\n    b\n\n    -\n      [ ] c",
    [
      ["a", null, 1, null],
      ["b", null, 1, null],
      ["c", "b", 2, false],
    ],
    [
      ["a", null, 1, null],
      ["More\nb", null, 1, null],
      ["c", "More\nb", 2, false],
    ],
  ],
  [
    "|99. a\n    b\n\n    1.\n       [ ] c",
    "99. \n100. |a\n     b\n\n     1.\n        [ ] c",
    [
      ["", null, 1, null],
      ["a\nb", null, 1, null],
      ["c", "a\nb", 2, false],
    ],
    [
      ["", null, 1, null],
      ["Morea\nb", null, 1, null],
      ["c", "Morea\nb", 2, false],
    ],
  ],
  [
    "> 99.| a\n>\n>     *\n>       [x] c",
    "> 99. \n> 100. |a\n>\n>      *\n>        [x] c",
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["c", "a", 2, true],
    ],
    [
      ["", null, 1, null],
      ["Morea", null, 1, null],
      ["c", "Morea", 2, true],
    ],
  ],
  [
    "9) |a\n\n   1.\n      [x] c",
    "9) \n10) |a\n\n    1.\n       [x] c",
    [
      ["", null, 1, null],
      ["a", null, 1, null],
      ["c", "a", 2, true],
    ],
    [
      ["", null, 1, null],
      ["Morea", null, 1, null],
      ["c", "Morea", 2, true],
    ],
  ],
  [
    "- a|\n\n  -\n    [ ] c",
    "- a\n\n- |-\n    [ ] c",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["c", "", 2, false],
    ],
    [
      ["a", null, 1, null],
      ["More", null, 1, null],
      ["c", "More", 2, false],
    ],
  ],
  [
    "1. a|\n\n   1.\n      [x] c",
    "1. a\n\n2. |1.\n      [x] c",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["c", "", 2, true],
    ],
    [
      ["a", null, 1, null],
      ["More", null, 1, null],
      ["c", "More", 2, true],
    ],
  ],
  [
    "> 1. a|\n>\n>    *\n>      [ ] c",
    "> 1. a\n>\n> 2. |*\n>      [ ] c",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["c", "", 2, false],
    ],
    [
      ["a", null, 1, null],
      ["More", null, 1, null],
      ["c", "More", 2, false],
    ],
  ],
  [
    "- a|\n\n   2. b\n\n        -\n          [ ] c",
    "- a\n\n- |2. b\n\n       -\n         [ ] c",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["b", "", 2, null],
      ["c", "b", 3, false],
    ],
    [
      ["a", null, 1, null],
      ["More", null, 1, null],
      ["b", "More", 2, null],
      ["c", "b", 3, false],
    ],
  ],
  [
    "- a|\n\n   2. b\n\n        *\n          [x] c",
    "- a\n\n- |2. b\n\n       *\n         [x] c",
    [
      ["a", null, 1, null],
      ["", null, 1, null],
      ["b", "", 2, null],
      ["c", "b", 3, true],
    ],
    [
      ["a", null, 1, null],
      ["More", null, 1, null],
      ["b", "More", 2, null],
      ["c", "b", 3, true],
    ],
  ],
] as const) {
  test(`the newline key keeps a bare marker over a task's box bare: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeMore(text, caret))).toEqual(typed);
  });
}
