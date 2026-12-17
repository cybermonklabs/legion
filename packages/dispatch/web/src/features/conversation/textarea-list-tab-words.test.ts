/**
 * Tab and Shift+Tab with the caret on a later line of an item's words, and the item they put right
 * under another item's words, whose own words, task's box or first block they then write on its
 * marker line as the editor does.
 */

import { expect, test } from "bun:test";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { editMade } from "./textarea-list-edits";
import { expectMarked, markedBox } from "./textarea-list-fixture";
import { listTabEdit } from "./textarea-list-tab";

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
    "1. Zero\n2. Alpha\n   mo|re\n2. Bravo",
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
    field.value = editMade(field.value, edit);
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
// nothing keeps the text and the selection`, `textarea-list-tab.test.ts`). GFM reads the box's
// item with the line break the editor holds as a space. `|` marks the caret, before and after the
// key.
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
    "1. Zero\n2. Al|pha\n   1. more\n2. Bravo",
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
    field.value = editMade(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}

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
    field.value = editMade(field.value, edit);
    field.setSelectionRange(edit.map(caret), edit.map(caret));
    expectMarked(field, after);
    expect(gfmItems(field.value)).toEqual(items);
  });
}
