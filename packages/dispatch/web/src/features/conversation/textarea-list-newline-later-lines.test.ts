/**
 * The newline key on a later line of an item's words, indented under the item or lazy, and in
 * words that start on the line after an empty marker line: it splits the item there as on its
 * marker line.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { pressNewline, typeZed } from "./textarea-list-fixture";

// A later line of an item's words, indented under the item or lazy at column 0, is a line of the
// item, as the editor holds its paragraph with each line break as a space, and the newline key
// there splits the item as on its marker line: the item keeps the words before the caret, and the
// new item, the next of its list, takes the rest of the line, the paragraph's later lines and the
// item's later blocks, with a numbered item's next number, a task's empty box and the blanks after
// the caret before its words, in a quote, in a sublist, inside markers that share a line, in a
// later paragraph and on a line that only looks like a marker alike. At the end of a line the new
// item's marker line holds no words, and the paragraph's later lines open its content. The
// editor's caret at the start of a line's words, a caret in its quotes and indent included,
// stands after the line break it holds as a space: the split takes the place of that line break,
// with the blanks before it, so the item's words end on the line before and no line of blanks
// parts its paragraph; a hard break there stays, with `[]()` after it, so it stays a break of the
// item's words. GFM reads the editor's items, with its line breaks written as spaces, after the
// key (`items`) and after `Zed` typed at the caret (`typed`). `|` marks the caret, before the key
// and after it.
for (const [before, after, items, typed] of [
  [
    "- One\n  more|",
    "- One\n  more\n- |",
    [
      ["One\nmore", null, 1, null],
      ["", null, 1, null],
    ],
    [
      ["One\nmore", null, 1, null],
      ["Zed", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  more|\n- Bravo",
    "- Zero\n- Alpha\n  more\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  mo|re\n- Bravo",
    "- Zero\n- Alpha\n  mo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\nmore|\n- Bravo",
    "- Zero\n- Alpha\nmore\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\nmo|re\n- Bravo",
    "- Zero\n- Alpha\nmo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. Zero\n2. Alpha\n   more|\n3. Bravo",
    "1. Zero\n2. Alpha\n   more\n3. |\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "9. Alpha\n   mo|re\n10. Bravo",
    "9. Alpha\n   mo\n10. |re\n10. Bravo",
    [
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "9. Alpha\n   more|\n   even\n10. Bravo",
    "9. Alpha\n   more\n10. |\n    even\n10. Bravo",
    [
      ["Alpha\nmore", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmore", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- [ ] Zero\n- [x] Alpha\n  mo|re\n- [ ] Bravo",
    "- [ ] Zero\n- [x] Alpha\n  mo\n- [ ] |re\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["Alpha\nmo", null, 1, true],
      ["re", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Zero", null, 1, false],
      ["Alpha\nmo", null, 1, true],
      ["Zedre", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ] Alpha\n  |more\n- [ ] Bravo",
    "- [ ] Alpha\n- [ ] |more\n- [ ] Bravo",
    [
      ["Alpha", null, 1, false],
      ["more", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Alpha", null, 1, false],
      ["Zedmore", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- Zero\n- Alpha\n  more|\n  - Kid\n- Bravo",
    "- Zero\n- Alpha\n  more\n- |\n  - Kid\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed", null, 1, null],
      ["Kid", "Zed", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  more|\n  even\n- Bravo",
    "- Zero\n- Alpha\n  more\n- |\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\nmore|\neven\n- Bravo",
    "- Zero\n- Alpha\nmore\n- |\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  |more\n- Bravo",
    "- Zero\n- Alpha\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n | more\n- Bravo",
    "- Zero\n- Alpha\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n|more\n- Bravo",
    "- Zero\n- Alpha\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\\\n  |more\n- Bravo",
    "- Zero\n- Alpha\\\n  []()\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha  \n  |more\n- Bravo",
    "- Zero\n- Alpha  \n  []()\n- |more\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- Alpha\n  mo|  re\n- Bravo",
    "- Zero\n- Alpha\n  mo\n- |  re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", null, 1, null],
      ["Zed  re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n>   mo|re\n> - Bravo",
    "> - Alpha\n>   mo\n> - |re\n> - Bravo",
    [
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n>   |more\n> - Bravo",
    "> - Alpha\n> - |more\n> - Bravo",
    [
      ["Alpha", null, 1, null],
      ["more", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zedmore", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "> - Alpha\nmo|re\n> - Bravo",
    "> - Alpha\nmo\n> - |re\n> - Bravo",
    [
      ["Alpha\nmo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha\nmo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n  - Alpha\n    mo|re\n- Bravo",
    "- Zero\n  - Alpha\n    mo\n  - |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", "Zero", 2, null],
      ["re", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmo", "Zero", 2, null],
      ["Zedre", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n  - Alpha\n    more|\n- Bravo",
    "- Zero\n  - Alpha\n    more\n  - |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["Alpha\nmore", "Zero", 2, null],
      ["Zed", "Zero", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- - Bravo\n    mo|re\n- Charlie",
    "- - Bravo\n    mo\n  - |re\n- Charlie",
    [
      ["", null, 1, null],
      ["Bravo\nmo", "", 2, null],
      ["re", "", 2, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["", null, 1, null],
      ["Bravo\nmo", "", 2, null],
      ["Zedre", "", 2, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n\n  Para\n  mo|re\n- Bravo",
    "- Alpha\n\n  Para\n  mo\n- |re\n- Bravo",
    [
      ["Alpha", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Alpha", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Alpha\n  2. Bravo|\n- Charlie",
    "- Alpha\n  2. Bravo\n- |\n- Charlie",
    [
      ["Alpha\n2. Bravo", null, 1, null],
      ["", null, 1, null],
      ["Charlie", null, 1, null],
    ],
    [
      ["Alpha\n2. Bravo", null, 1, null],
      ["Zed", null, 1, null],
      ["Charlie", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key on a later line of an item's words splits that item: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}

// An item whose marker line holds nothing after the marker, or a task's box alone, can hold its
// first paragraph on the lines after it, and the editor holds those words as the item's own: the
// newline key on any line of them, the first included, splits the item there as the editor's
// Enter does, in a bullet, a bare marker's and a numbered item, a task, a quote, and with a
// sublist, a line of words that would open a block and later items. The marker line stays as it
// is, and the new item's marker takes one space after it, whatever blanks the marker line holds,
// where they would widen the new item's padding. At the start of a task's words, the task keeps its
// box and its lines, and a new unchecked empty task goes above it. Where the split
// leaves the task with no words
// before the caret, or gives the new task none, the box writes the empty task as `- [ ]`, keeping
// the box so that words typed after it make the task, though GFM reads `[ ]` alone as words with
// no box; the editor's stored Markdown writes it as `*`, with no box.
// GFM reads the editor's items, with its line breaks written as spaces, after the key (`items`)
// and after `Zed` typed at the caret (`typed`). `|` marks the caret, before the key and after it.
for (const [before, after, items, typed] of [
  [
    "- Zero\n- \n  more\n  ev|en\n- Bravo",
    "- Zero\n- \n  more\n  ev\n- |en\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\nev", null, 1, null],
      ["en", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more\nev", null, 1, null],
      ["Zeden", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more\n  even|\n- Bravo",
    "- Zero\n- \n  more\n  even\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more\n  |even\n- Bravo",
    "- Zero\n- \n  more\n- |even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["Zedeven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  mo|re\n  even\n- Bravo",
    "- Zero\n- \n  mo\n- |re\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more|\n  even\n- Bravo",
    "- Zero\n- \n  more\n- |\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["even", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["Zed\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  |more\n  even\n- Bravo",
    "- Zero\n- \n- |more\n  even\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["more\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["", null, 1, null],
      ["Zedmore\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n- \n  more|\n- Bravo",
    "- Zero\n- \n  more\n- |\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n-\n  mo|re\n- Bravo",
    "- Zero\n-\n  mo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- Zero\n-   \n  mo|re\n- Bravo",
    "- Zero\n-   \n  mo\n- |re\n- Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. Zero\n2. \n   mo|re\n   even\n3. Bravo",
    "1. Zero\n2. \n   mo\n3. |re\n   even\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["re\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["mo", null, 1, null],
      ["Zedre\neven", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "1. Zero\n2. \n   more\n   even|\n3. Bravo",
    "1. Zero\n2. \n   more\n   even\n3. |\n3. Bravo",
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["Zero", null, 1, null],
      ["more\neven", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "9. \n   mo|re\n10. Bravo",
    "9. \n   mo\n10. |re\n10. Bravo",
    [
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- [ ] Zero\n- [ ]\n  mo|re\n  even\n- [ ] Bravo",
    "- [ ] Zero\n- [ ]\n  mo\n- [ ] |re\n  even\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["mo", null, 1, false],
      ["re\neven", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Zero", null, 1, false],
      ["mo", null, 1, false],
      ["Zedre\neven", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ] Zero\n- [x]\n  more\n  ev|en\n- [ ] Bravo",
    "- [ ] Zero\n- [x]\n  more\n  ev\n- [ ] |en\n- [ ] Bravo",
    [
      ["Zero", null, 1, false],
      ["more\nev", null, 1, true],
      ["en", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["Zero", null, 1, false],
      ["more\nev", null, 1, true],
      ["Zeden", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ]\n  |more\n- [ ] Bravo",
    "- [ ] \n- [ ]\n  |more\n- [ ] Bravo",
    [
      ["[ ]", null, 1, null],
      ["more", null, 1, false],
      ["Bravo", null, 1, false],
    ],
    [
      ["[ ]", null, 1, null],
      ["Zedmore", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "- [ ]\n  more|\n- [ ] Bravo",
    "- [ ]\n  more\n- [ ] |\n- [ ] Bravo",
    [
      ["more", null, 1, false],
      ["[ ]", null, 1, null],
      ["Bravo", null, 1, false],
    ],
    [
      ["more", null, 1, false],
      ["Zed", null, 1, false],
      ["Bravo", null, 1, false],
    ],
  ],
  [
    "> - \n>   mo|re\n> - Bravo",
    "> - \n>   mo\n> - |re\n> - Bravo",
    [
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- \n  mo|re\n  - Kid\n- Bravo",
    "- \n  mo\n- |re\n  - Kid\n- Bravo",
    [
      ["mo", null, 1, null],
      ["re", null, 1, null],
      ["Kid", "re", 2, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["mo", null, 1, null],
      ["Zedre", null, 1, null],
      ["Kid", "Zedre", 2, null],
      ["Bravo", null, 1, null],
    ],
  ],
  [
    "- \n  ab |- cd\n- Bravo",
    "- \n  ab \n- |\\- cd\n- Bravo",
    [
      ["ab", null, 1, null],
      ["- cd", null, 1, null],
      ["Bravo", null, 1, null],
    ],
    [
      ["ab", null, 1, null],
      ["Zed- cd", null, 1, null],
      ["Bravo", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key in words that start after an empty marker line splits that item: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}

// In a later paragraph of a task whose box two or more blanks follow, the new item's task box
// takes one space, as the editor writes a new task: the box's blanks opened only the item's first
// words, so copied into the new item they would open its words with a blank. `|` marks the caret,
// before the key and after it.
for (const [before, after, items, typed] of [
  [
    "- [ ]  a b\n\n|  para",
    "- [ ]  a b\n\n- [ ] |para",
    [
      [" a b", null, 1, false],
      ["para", null, 1, false],
    ],
    [
      [" a b", null, 1, false],
      ["Zedpara", null, 1, false],
    ],
  ],
  [
    "- [ ]  a b\n\n  |para",
    "- [ ]  a b\n\n- [ ] |para",
    [
      [" a b", null, 1, false],
      ["para", null, 1, false],
    ],
    [
      [" a b", null, 1, false],
      ["Zedpara", null, 1, false],
    ],
  ],
  [
    "- [ ]  a b\n\n  pa|ra",
    "- [ ]  a b\n\n  pa\n- [ ] |ra",
    [
      [" a b", null, 1, false],
      ["ra", null, 1, false],
    ],
    [
      [" a b", null, 1, false],
      ["Zedra", null, 1, false],
    ],
  ],
  [
    "- [x]   a b\n\n  |para",
    "- [x]   a b\n\n- [ ] |para",
    [
      ["  a b", null, 1, true],
      ["para", null, 1, false],
    ],
    [
      ["  a b", null, 1, true],
      ["Zedpara", null, 1, false],
    ],
  ],
] as const) {
  test(`the newline key gives a task's new item in a later paragraph a box with one space: ${JSON.stringify(before)}`, () => {
    const caret = after.indexOf("|");
    const text = after.replace("|", "");
    expect(pressNewline(before.replace("|", ""), before.indexOf("|"))).toEqual({ caret, text });
    expect(gfmItems(text)).toEqual(items);
    expect(gfmItems(typeZed(text, caret))).toEqual(typed);
  });
}
