import { expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { EditorState, type ProseMirrorNode } from "@legion/proof-editor/testing";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { editMade } from "./textarea-list-edits";
import {
  applyNewlineEdit,
  COMMAND_ENGINES,
  type CommandEngine,
  editorTab,
  expectMarked,
  markedBox,
  standInExecCommand,
  typeZed,
} from "./textarea-list-fixture";
import { listenListTyping } from "./textarea-list-keys";
import { listTabEdit } from "./textarea-list-tab";
import { listTypingEdit } from "./textarea-list-typing";

const engine = createHeadlessProof();

/** Where the first paragraph of the list item `index`, counted in document order, of `doc`
 *  starts, and whether that paragraph is empty. */
function firstParagraph(doc: ProseMirrorNode, index: number) {
  let seen = 0;
  let found: { readonly at: number; readonly empty: boolean } | undefined;
  doc.descendants((node, position) => {
    if (found !== undefined) return false;
    if (node.type.name !== "list_item" || seen++ !== index) return true;
    const first = node.firstChild;
    if (first?.type.name === "paragraph")
      found = { at: position + 2, empty: first.content.size === 0 };
    return false;
  });
  if (found === undefined) throw new Error(`No list item ${index} opens with a paragraph`);
  return found;
}

/** What the Proof editor holds and writes when `typed` is typed at the start of the first
 *  paragraph of the list item `index`, counted in document order, of `doc`: whether that
 *  paragraph was empty, and the Markdown the editor then writes. */
async function typeInItem(doc: ProseMirrorNode, index: number, typed: string) {
  const proof = await engine;
  const { at, empty } = firstParagraph(doc, index);
  const state = EditorState.create({ doc, schema: proof.schema });
  const saved = proof.serializeMarkdown(state.apply(state.tr.insertText(typed, at)).doc);
  return { empty, saved };
}

/** `typeInItem` in the document the Proof editor opens `markdown` as. */
async function editorTyping(markdown: string, index: number, typed: string) {
  return typeInItem((await engine).parseMarkdown(markdown), index, typed);
}

// On a line of two markers the outer item's content opens with its sublist, and the document
// editor holds an empty paragraph before that sublist, where the caret at the start of the outer
// item's words, right before the inner marker, stands. Words typed there go into that paragraph,
// so the box writes them on the outer item's line and moves the inner marker to a line of its own
// at the outer item's content column, inside the line's quotes, where a quote with no blank after
// its `>` takes one before the spaces after it; the caret ends after them. Where
// the inner item cannot start right after a paragraph's line, as an item with nothing after its
// marker or one numbered other than 1, a blank line goes between, as the editor writes one. GFM
// reads the box's text with the items of the Markdown the editor writes. `|` marks the caret, and
// `item` counts, in document order, the item the editor types in.
for (const [before, item, after] of [
  ["- |- Bravo", 0, "- Zed\n  - Bravo"],
  ["- Alpha\n- |- Bravo", 1, "- Alpha\n- Zed\n  - Bravo"],
  ["1. |- Bravo", 0, "1. Zed\n   - Bravo"],
  ["- |1. Bravo", 0, "- Zed\n  1. Bravo"],
  ["- |2. Bravo", 0, "- Zed\n\n  2. Bravo"],
  ["- |10. Bravo", 0, "- Zed\n\n  10. Bravo"],
  ["- |- [ ] Bravo", 0, "- Zed\n  - [ ] Bravo"],
  ["> - |- Bravo", 0, "> - Zed\n>   - Bravo"],
  [">- |- Bravo", 0, ">- Zed\n>   - Bravo"],
  [">- > - |- Bravo", 1, ">- > - Zed\n>   >   - Bravo"],
  ["-\t|- Bravo", 0, "-\tZed\n    - Bravo"],
  ["- Alpha\n  - |- Bravo", 1, "- Alpha\n  - Zed\n    - Bravo"],
  ["- |- Bravo\n  - Charlie\n- Delta", 0, "- Zed\n  - Bravo\n  - Charlie\n- Delta"],
  ["- |- ", 0, "- Zed\n\n  - "],
  ["- |-", 0, "- Zed\n\n  -"],
  ["> - |- ", 0, "> - Zed\n>\n>   - "],
  ["- > - |- ", 1, "- > - Zed\n  >\n  >   - "],
  ["- > - |2. Bravo", 1, "- > - Zed\n  >\n  >   2. Bravo"],
  ["- |-\n  - Bravo", 0, "- Zed\n\n  -\n  - Bravo"],
  ["- |- - Bravo", 0, "- Zed\n  - - Bravo"],
  ["- - |- Bravo", 1, "- - Zed\n    - Bravo"],
] as const) {
  test(`typing before the inner marker of a line of two markers writes the outer item's words: ${JSON.stringify(before)}`, async () => {
    const caret = before.indexOf("|");
    const text = before.replace("|", "");
    const edit = listTypingEdit(text, caret, "Zed");
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No typing edit");
    expect(applyNewlineEdit(text, edit)).toEqual({ caret: caret + 3, text: after });
    const editor = await editorTyping(text, item, "Zed");
    expect(editor.empty).toBe(true);
    expect(gfmItems(editor.saved).some(([words]) => words === "Zed")).toBe(true);
    expect(gfmItems(after)).toEqual(gfmItems(editor.saved));
  });
}

// A caret before the outer item's words on a line of two markers, at the line's start or in its
// indent, quote prefix, marker or padding, stands at the start of those words, as the list keys
// read it: the document editor has no place before them. The words typed there go in at that
// start, as at the caret right before the inner marker, and the edit there replaces nothing, so
// the line keeps its prefix and outer marker and one undo gives back the text as it was. `|` marks
// the caret before and after the typing, and `item` counts, in document order, the item the
// editor types in.
for (const [before, item, after] of [
  ["|- - Bravo", 0, "- Zed|\n  - Bravo"],
  ["-| - Bravo", 0, "- Zed|\n  - Bravo"],
  ["- Alpha\n|- - Bravo", 1, "- Alpha\n- Zed|\n  - Bravo"],
  ["- Alpha\n-| - Bravo", 1, "- Alpha\n- Zed|\n  - Bravo"],
  ["|1. - Bravo", 0, "1. Zed|\n   - Bravo"],
  ["1|. - Bravo", 0, "1. Zed|\n   - Bravo"],
  ["1.| - Bravo", 0, "1. Zed|\n   - Bravo"],
  ["|> - - Bravo", 0, "> - Zed|\n>   - Bravo"],
  [">| - - Bravo", 0, "> - Zed|\n>   - Bravo"],
  ["> |- - Bravo", 0, "> - Zed|\n>   - Bravo"],
  ["> -| - Bravo", 0, "> - Zed|\n>   - Bravo"],
  ["|> 1. - Bravo", 0, "> 1. Zed|\n>    - Bravo"],
  ["- Alpha\n|  - - Bravo", 1, "- Alpha\n  - Zed|\n    - Bravo"],
  ["- Alpha\n  |- - Bravo", 1, "- Alpha\n  - Zed|\n    - Bravo"],
  ["- | - Bravo", 0, "-  Zed|\n   - Bravo"],
  ["|- 2. Bravo", 0, "- Zed|\n\n  2. Bravo"],
  ["|- - ", 0, "- Zed|\n\n  - "],
  ["|- - - Bravo", 0, "- Zed|\n  - - Bravo"],
] as const) {
  test(`typing before the outer item's words on a line of two markers writes them at their start: ${JSON.stringify(before)}`, async () => {
    const caret = before.indexOf("|");
    const text = before.replace("|", "");
    const to = after.indexOf("|");
    const typed = after.replace("|", "");
    const edit = listTypingEdit(text, caret, "Zed");
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No typing edit");
    expect([edit.start, edit.end]).toEqual([to - "Zed".length, to - "Zed".length]);
    expect(applyNewlineEdit(text, edit)).toEqual({ caret: to, text: typed });
    const editor = await editorTyping(text, item, "Zed");
    expect(editor.empty).toBe(true);
    expect(gfmItems(typed)).toEqual(gfmItems(editor.saved));
  });
}

// Tab on an item whose content opens with an empty item of its sublist, under an item with words,
// leaves `- - ` on a line that continues that item's paragraph, where CommonMark reads the empty
// item's marker as the moved item's words, while the document editor's moved item keeps its
// empty paragraph and its sublist. Words typed where Tab leaves the caret, at the start of the
// moved item's words, or anywhere before them on their line, go into that paragraph, and the
// empty item moves to a line of its own after a blank line, inside the line's quotes, so GFM reads
// the items of the Markdown the editor writes after its own Tab and the same typing. `|` marks
// the start of the item's words in `before`, where Tab is pressed from the line's start on, where
// Tab leaves the caret in `tabbed`, and the caret after the typing in `typed`.
for (const [before, tabbed, typed, items] of [
  [
    "- Alpha\n- |- \n- Charlie",
    "- Alpha\n  - |- \n- Charlie",
    "- Alpha\n  - Zed|\n\n    - \n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["", "Zed", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "> - Alpha\n> - |- \n> - Charlie",
    "> - Alpha\n>   - |- \n> - Charlie",
    "> - Alpha\n>   - Zed|\n>\n>     - \n> - Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["", "Zed", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "1. Alpha\n2. |- \n3. Charlie",
    "1. Alpha\n   1. |- \n3. Charlie",
    "1. Alpha\n   1. Zed|\n\n      - \n3. Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["", "Zed", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- |1. \n- Charlie",
    "- Alpha\n  - |1. \n- Charlie",
    "- Alpha\n  - Zed|\n\n    1. \n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["", "Zed", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
  [
    "- Alpha\n- |- \n  - Bravo\n- Charlie",
    "- Alpha\n  - |- \n    - Bravo\n- Charlie",
    "- Alpha\n  - Zed|\n\n    - \n    - Bravo\n- Charlie",
    [
      ["Alpha", null, 1, null],
      ["Zed", "Alpha", 2, null],
      ["", "Zed", 3, null],
      ["Bravo", "Zed", 3, null],
      ["Charlie", null, 1, null],
    ],
  ],
] as const) {
  test(`typing after Tab keeps the empty item the moved item's sublist opens with: ${JSON.stringify(before)}`, async () => {
    const seed = before.replace("|", "");
    const words = before.indexOf("|");
    const text = tabbed.replace("|", "");
    const place = tabbed.indexOf("|");
    const after = { caret: typed.indexOf("|"), text: typed.replace("|", "") };
    for (let caret = seed.lastIndexOf("\n", words) + 1; caret <= words; caret++) {
      const tab = listTabEdit(seed, caret, false);
      expect(tab).toBeDefined();
      if (tab === undefined) throw new Error("No Tab edit");
      expect(editMade(seed, tab)).toBe(text);
      expect(tab.map(caret)).toBe(place);
      const edit = listTypingEdit(text, tab.map(caret), "Zed");
      expect(edit).toBeDefined();
      if (edit === undefined) throw new Error("No typing edit");
      expect(applyNewlineEdit(text, edit)).toEqual(after);
    }
    for (let caret = text.lastIndexOf("\n", place) + 1; caret <= place; caret++) {
      const edit = listTypingEdit(text, caret, "Zed");
      expect(edit).toEqual({
        caret: after.caret,
        end: place,
        start: place,
        text: after.text.slice(place, after.text.length - text.length + place),
      });
    }
    expect(gfmItems(after.text)).toEqual(items);
    const moved = await editorTab(seed, false, ["", 0]);
    if (moved === undefined || moved === "kept") throw new Error("Tab moves no list item 1");
    const editor = await editorTyping(moved, 1, "Zed");
    expect(editor.empty).toBe(true);
    expect(gfmItems(editor.saved)).toEqual(items);
  });
}

// Anywhere else typing is the browser's own: in or after the inner marker, in the inner item's
// words, on a line of one marker, its start included, on a task's line, whose box GFM reads as the
// outer item's and whose words then hold the dash, its start included, on a line of three dashes,
// which is a rule, under an item's words too, and in code. A dash that CommonMark reads as an
// item's words stays words after a task's box and where the item stands in no other item. Where
// the editor has a place there, the start of an item's first paragraph, the box's own typing
// writes what GFM reads as the Markdown the editor writes after the same typing; `item` counts
// that item in document order, or is null, as where the browser types before a marker and the
// editor at the start of its item's words.
for (const [before, item] of [
  ["- -| Bravo", null],
  ["- - |Bravo", 1],
  ["- - Bra|vo", null],
  ["- - Bravo|", null],
  ["- |Bravo", 0],
  ["|- Bravo", null],
  ["- [ ] |- Bravo", 0],
  ["|- [ ] - Bravo", null],
  ["- |- -", null],
  ["|- - -", null],
  ["- Alpha\n  - - |- ", null],
  ["```\n- |- Bravo", null],
  ["```\n|- - Bravo", null],
  ["    - |- Bravo", null],
  ["|    - - Bravo", null],
  ["- Alpha\n  - [ ] |- \n- Charlie", 1],
  ["Para\n- |- ", 0],
  ["> Para\n> - |- ", 0],
] as const) {
  test(`typing stays the browser's own: ${JSON.stringify(before)}`, async () => {
    const caret = before.indexOf("|");
    const text = before.replace("|", "");
    expect(listTypingEdit(text, caret, "Zed")).toBeUndefined();
    if (item === null) return;
    expect(gfmItems(typeZed(text, caret))).toEqual(
      gfmItems((await editorTyping(text, item, "Zed")).saved)
    );
  });
}

// A line of two markers alone right under an item's words reads in the box as an empty item that
// holds an empty item, as Tab writes them there, though GFM reads the inner marker as the outer
// item's words. Words typed at the start of the outer item's words, right before the inner
// marker, go into the outer item, and its empty item moves to a line of its own after a blank
// line, inside the line's quotes, as after Tab (above). `|` marks the caret before the typing.
test("typing before the inner marker of a line of markers under an item's words writes the outer item's words", () => {
  const before = "- Alpha\n  - |-\n- Charlie";
  const caret = before.indexOf("|");
  const text = before.replace("|", "");
  const edit = listTypingEdit(text, caret, "Zed");
  if (edit === undefined) throw new Error("No typing edit");
  const typed = "- Alpha\n  - Zed\n\n    -\n- Charlie";
  expect(applyNewlineEdit(text, edit)).toEqual({ caret: caret + 3, text: typed });
  expect(gfmItems(typed)).toEqual([
    ["Alpha", null, 1, null],
    ["Zed", "Alpha", 2, null],
    ["", "Zed", 3, null],
    ["Charlie", null, 1, null],
  ]);
});

// Blanks alone, spaces or tabs, typed at the start of the outer item's words on a line of two
// markers, or before those words on their line, add nothing: the edit puts nothing in place of
// nothing and leaves the caret where it was, so the box cancels the input. Markdown holds no
// blanks at the start of an item's words, so neither does the document editor's item: in the box a
// blank there would widen the outer marker's padding or move the marker, and the lines under the
// line would move to other items. `|` marks the caret.
for (const before of [
  "- Alpha\n|- - Bravo",
  "- Alpha\n-| - Bravo",
  "- Alpha\n- |- Bravo",
  "|> - - Bravo",
  "> - |- Bravo",
] as const) {
  for (const data of [" ", "\t", "   "] as const) {
    test(`blanks typed alone at a line of two markers add nothing: ${JSON.stringify(data)} in ${JSON.stringify(before)}`, () => {
      const caret = before.indexOf("|");
      expect(listTypingEdit(before.replace("|", ""), caret, data)).toEqual({
        caret,
        end: caret,
        start: caret,
        text: "",
      });
    });
  }
}

// Words that start with blanks go in there as the same words without them: blanks after the outer
// marker would widen its padding, five of them making the words code, blanks before it would move
// it, and the document editor's paste drops them. So the edit is the one of `Zed`: it replaces
// nothing, so one undo gives back the text as it was, and the caret ends after the words. `|`
// marks the caret.
for (const before of [
  "- Alpha\n|- - Bravo",
  "- Alpha\n-| - Bravo",
  "- Alpha\n- |- Bravo",
] as const) {
  for (const data of [" Zed", "  Zed", "    Zed", "\tZed", " \t Zed"] as const) {
    test(`words that start with blanks go in at a line of two markers as the words alone do: ${JSON.stringify(data)} in ${JSON.stringify(before)}`, () => {
      const caret = before.indexOf("|");
      const text = before.replace("|", "");
      const edit = listTypingEdit(text, caret, data);
      expect(edit).toEqual({ caret: 13, end: 10, start: 10, text: "Zed\n  " });
      expect(edit).toEqual(listTypingEdit(text, caret, "Zed"));
    });
  }
}

// Words that start with a blank leave what stands under a line of two markers where it was, at the
// line's start and right before the inner marker alike: Kid, an item of the inner item's sublist,
// stays under the inner item, and Second, a later item of the outer item's sublist, beside it
// under the outer item, now Zed, in a numbered list, in a quote and under a task too. GFM reads
// the items of the Markdown the document editor writes after `Zed`, which its paste of ` Zed`
// gives. `carets` are the line's start and the place before the inner marker.
for (const [text, carets, after, items] of [
  [
    "- Alpha\n- - Bravo\n    - Kid",
    [8, 10],
    "- Alpha\n- Zed\n  - Bravo\n    - Kid",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Kid", "Bravo", 3, null],
    ],
  ],
  [
    "- Alpha\n- - Bravo\n  - Second",
    [8, 10],
    "- Alpha\n- Zed\n  - Bravo\n  - Second",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Second", "Zed", 2, null],
    ],
  ],
  [
    "1. Alpha\n2. 1. Bravo\n      1. Kid",
    [9, 12],
    "1. Alpha\n2. Zed\n   1. Bravo\n      1. Kid",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Kid", "Bravo", 3, null],
    ],
  ],
  [
    "> - Alpha\n> - - Bravo\n>     - Kid",
    [10, 14],
    "> - Alpha\n> - Zed\n>   - Bravo\n>     - Kid",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Kid", "Bravo", 3, null],
    ],
  ],
  [
    "- Alpha\n- - [ ] Bravo\n    - Kid",
    [8, 10],
    "- Alpha\n- Zed\n  - [ ] Bravo\n    - Kid",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, false],
      ["Kid", "Bravo", 3, null],
    ],
  ],
] as const) {
  for (const caret of carets) {
    test(`words that start with a blank keep what stands under a line of two markers: ${JSON.stringify(text)} at ${caret}`, async () => {
      const place = carets[1];
      const edit = listTypingEdit(text, caret, " Zed");
      expect(edit).toBeDefined();
      if (edit === undefined) throw new Error("No typing edit");
      expect([edit.start, edit.end]).toEqual([place, place]);
      expect(applyNewlineEdit(text, edit)).toEqual({ caret: place + "Zed".length, text: after });
      expect(gfmItems(after)).toEqual(items);
      const editor = await editorTyping(text, 1, "Zed");
      expect(editor.empty).toBe(true);
      expect(gfmItems(editor.saved)).toEqual(items);
    });
  }
}

// Anywhere else blanks alone, and words that start with blanks, stay the browser's own: after the
// inner marker or in its padding, in the inner item's words, on a line of one marker, its start
// included, and on a task's line. `|` marks the caret.
for (const before of [
  "- - |Bravo",
  "- -| Bravo",
  "- - Bra|vo",
  "- |Bravo",
  "|- Bravo",
  "- [ ] |- Bravo",
] as const) {
  for (const data of [" ", "\t", " Zed"] as const) {
    test(`typing ${JSON.stringify(data)} stays the browser's own: ${JSON.stringify(before)}`, () => {
      expect(listTypingEdit(before.replace("|", ""), before.indexOf("|"), data)).toBeUndefined();
    });
  }
}

// Line breaks with no words, blanks among them too, and no data stay the browser's own at a line
// of two markers as well. `|` marks the caret.
for (const before of ["- Alpha\n|- - Bravo", "- Alpha\n- |- Bravo"] as const) {
  for (const data of ["\n", "\r\n", " \n ", "\t\n", ""] as const) {
    test(`typing ${JSON.stringify(data)} at a line of two markers stays the browser's own: ${JSON.stringify(before)}`, () => {
      expect(listTypingEdit(before.replace("|", ""), before.indexOf("|"), data)).toBeUndefined();
    });
  }
}

/** A typed character's `beforeinput`, fired on `field` as the browser fires it; returns whether a
 *  listener cancelled it. */
function typeInto(field: HTMLTextAreaElement, data: string, init: InputEventInit = {}): boolean {
  const input = new InputEvent("beforeinput", {
    cancelable: true,
    data,
    inputType: "insertText",
    ...init,
  });
  return !field.dispatchEvent(input);
}

/** The browser's own writing of `data` in place of `from`..the selection's end, which leaves the
 *  caret after it. happy-dom's `setRangeText` puts the caret at the end of the whole text in its
 *  "end" mode, so the caret is placed here. */
function write(field: HTMLTextAreaElement, data: string, from = field.selectionStart): void {
  field.setRangeText(data, from, field.selectionEnd);
  field.setSelectionRange(from + data.length, from + data.length);
}

/** An input of `inputType` that puts `data` in at the selection, as the browser makes it: its
 *  `beforeinput`, then, where no listener cancelled it, `data` in place of the selection. */
function insert(field: HTMLTextAreaElement, inputType: string, data: string): void {
  if (!typeInto(field, data, { inputType })) write(field, data);
}

/** A composition event fired on `field` as the browser fires it. happy-dom's `CompositionEvent`
 *  is a plain `Event`, so the words it carries are set on it. */
function compose(field: HTMLTextAreaElement, type: string, data = ""): void {
  field.dispatchEvent(Object.assign(new Event(type), { data }));
}

/** The part of `data` that the browser writes into the box in place of `replaced` characters: all
 *  of it, or as much of its start as the box's `maxLength` leaves room for. */
function fitting(field: HTMLTextAreaElement, data: string, replaced: number): string {
  const { maxLength, value } = field;
  return maxLength < 0 ? data : data.slice(0, Math.max(0, maxLength - value.length + replaced));
}

/** An input method's composition of `data` at the selection, as Chrome makes it: its start, the
 *  composition's own input, which cannot be cancelled, `data` in place of the selection, cut at
 *  the box's `maxLength`, and its end, which carries `data`. */
function composeWords(field: HTMLTextAreaElement, data: string): void {
  compose(field, "compositionstart");
  field.dispatchEvent(
    new InputEvent("beforeinput", { data, inputType: "insertCompositionText", isComposing: true })
  );
  write(field, fitting(field, data, field.selectionEnd - field.selectionStart));
  compose(field, "compositionend", data);
}

/** A drop of `data` at `at` of the box's text, as the browser makes it: the drop's `beforeinput`,
 *  which leaves the selection where it was, as Firefox's does, then, where no listener cancelled
 *  it, `data` cut at the box's `maxLength`, written at `at` and selected, as Chrome leaves the
 *  dropped words, and the drop's `input`. */
function dropWords(field: HTMLTextAreaElement, data: string, at: number): void {
  if (typeInto(field, data, { inputType: "insertFromDrop" })) return;
  const dropped = fitting(field, data, 0);
  field.setRangeText(dropped, at, at);
  field.setSelectionRange(at, at + dropped.length);
  field.dispatchEvent(new InputEvent("input", { data, inputType: "insertFromDrop" }));
}

/** Each way the words `words` reach the caret: one input, a key for each character, a paste, a
 *  drop at the caret's place, and an input method. */
function waysOf(words: string) {
  return {
    composition: (field: HTMLTextAreaElement) => composeWords(field, words),
    insertFromDrop: (field: HTMLTextAreaElement) => dropWords(field, words, field.selectionStart),
    insertFromPaste: (field: HTMLTextAreaElement) => insert(field, "insertFromPaste", words),
    insertText: (field: HTMLTextAreaElement) => insert(field, "insertText", words),
    keys: (field: HTMLTextAreaElement) => {
      for (const key of words) insert(field, "insertText", key);
    },
  } as const;
}

/** Each way the word `Zed` reaches the caret (`waysOf`). */
const WAYS = waysOf("Zed");

/** Each way the words ` Zed`, a blank and then a word, reach the caret (`waysOf`). */
const BLANK_WAYS = waysOf(" Zed");

/** Puts list typing (`listenListTyping`) and the stand-in command (`standInExecCommand`), with
 *  `engine`'s events, on `field` for `check`, which reads the commands the box ran, and takes both
 *  off after it. */
function withListTyping(
  field: HTMLTextAreaElement,
  check: (commands: readonly (readonly [string, string | undefined])[]) => void,
  engine: CommandEngine = "Chromium"
): void {
  const stopListTyping = listenListTyping(field);
  const { commands, restore } = standInExecCommand(field, engine);
  try {
    check(commands);
  } finally {
    restore();
    stopListTyping();
  }
}

// The first character typed there, or before the outer item's words on their line, goes in at the
// start of those words, with the inner marker's new line and indent, as one native insertText, and
// the box takes it in place of the browser's own typing. The caret then stands after the typed
// character, where the next characters are the browser's own typing. Where the engine fires a
// `beforeinput` for that insertText, as WebKit does, that input is the command's own, which the box
// takes as no typing. `|` marks the caret before and after the typing.
for (const engine of COMMAND_ENGINES) {
  for (const [before, command, after] of [
    ["- Alpha\n|- - Bravo", "Z\n  ", "- Alpha\n- Z|\n  - Bravo"],
    ["- Alpha\n-| - Bravo", "Z\n  ", "- Alpha\n- Z|\n  - Bravo"],
    ["- Alpha\n- |- Bravo", "Z\n  ", "- Alpha\n- Z|\n  - Bravo"],
    ["|> 1. - Bravo", "Z\n>    ", "> 1. Z|\n>    - Bravo"],
  ] as const) {
    test(`typing before the inner marker makes one insertText and leaves the caret after the typed words in ${engine}: ${JSON.stringify(before)}`, () => {
      const field = markedBox(before);
      withListTyping(
        field,
        (commands) => {
          expect(typeInto(field, "Z")).toBe(true);
          expect(commands).toEqual([["insertText", command]]);
          expectMarked(field, after);
          expect(typeInto(field, "e")).toBe(false);
          expect(commands).toHaveLength(1);
        },
        engine
      );
    });
  }
}

// Words that reach the caret at the start of a line of two markers, or right before its inner
// marker, go on the outer item's line whichever way they come: inserted as one input, typed key
// by key, pasted, dropped, or written with an input method. The box reads a composition's words
// once it ends, and a drop's once the browser has dropped them. Each makes one native insertText,
// and the caret ends after the words, so the box holds the text the document editor writes for
// the same words (the rows above that compare the two). `|` marks the caret before and after.
for (const [before, after] of [
  ["|- - Bravo", "- Zed|\n  - Bravo"],
  ["- |- Bravo", "- Zed|\n  - Bravo"],
  ["- Alpha\n|- - Bravo", "- Alpha\n- Zed|\n  - Bravo"],
  ["- Alpha\n- |- Bravo", "- Alpha\n- Zed|\n  - Bravo"],
] as const) {
  for (const way of Object.keys(WAYS) as (keyof typeof WAYS)[]) {
    test(`words that reach the caret by ${way} at the start of a line of two markers or before its inner marker go on the outer item's line: ${JSON.stringify(before)}`, () => {
      const field = markedBox(before);
      withListTyping(field, (commands) => {
        WAYS[way](field);
        expect(commands.map(([command]) => command)).toEqual(["insertText"]);
        expectMarked(field, after);
      });
    });
  }
}

// Words that start with a blank, such as ` Zed`, go in at the start of a line of two markers, or
// right before its inner marker, as `Zed` does, whichever way they come, and Kid stays under the
// inner item, as the document editor holds the items after ` Zed` is pasted into the outer item's
// empty paragraph. Typed key by key, the blank's own input is cancelled with no command, so it
// adds no undo step, and `Z` makes the one native insertText; inserted or pasted, the words make
// it; written with an input method or dropped, the browser writes them, and the box's one
// insertText takes the blank out again. `|` marks the caret before and after.
for (const [before, after] of [
  ["- Alpha\n|- - Bravo\n    - Kid", "- Alpha\n- Zed|\n  - Bravo\n    - Kid"],
  ["- Alpha\n- |- Bravo\n    - Kid", "- Alpha\n- Zed|\n  - Bravo\n    - Kid"],
  ["> - |- Bravo\n>     - Kid", "> - Zed|\n>   - Bravo\n>     - Kid"],
] as const) {
  for (const way of Object.keys(BLANK_WAYS) as (keyof typeof BLANK_WAYS)[]) {
    test(`words that start with a blank and reach a line of two markers by ${way} go in as the words alone do: ${JSON.stringify(before)}`, () => {
      const field = markedBox(before);
      withListTyping(field, (commands) => {
        BLANK_WAYS[way](field);
        expect(commands.map(([command]) => command)).toEqual(["insertText"]);
        expectMarked(field, after);
        expect(gfmItems(field.value).slice(-3)).toEqual([
          ["Zed", null, 1, null],
          ["Bravo", "Zed", 2, null],
          ["Kid", "Bravo", 3, null],
        ]);
      });
    });
  }
}

// A blank or a tab alone that reaches the start of a line of two markers, or the place right
// before its inner marker, adds nothing whichever way it comes. Typed, inserted or pasted, its
// input is cancelled with no edit, so it adds no undo step; written with an input method or
// dropped, the browser writes it, and the box's one native edit, an `insertText` of nothing over
// it, takes it out again. Either way the box holds the text it held, with the caret where it
// stood. `|` marks the caret.
for (const before of [
  "- Alpha\n|- - Bravo\n    - Kid",
  "- Alpha\n- |- Bravo\n    - Kid",
] as const) {
  for (const blank of [" ", "\t"] as const) {
    const ways = waysOf(blank);
    for (const way of Object.keys(ways) as (keyof typeof ways)[]) {
      test(`a blank alone that reaches a line of two markers by ${way} adds nothing: ${JSON.stringify(blank)} in ${JSON.stringify(before)}`, () => {
        const field = markedBox(before);
        withListTyping(field, (commands) => {
          ways[way](field);
          const written = way === "composition" || way === "insertFromDrop";
          expect(commands).toEqual(written ? [["insertText", ""]] : []);
          expectMarked(field, before);
        });
      });
    }
  }
}

// Words of more than one line, pasted or dropped there, go in with each line after the first at
// the inner marker's column, inside the line's quotes, and an empty line as the quotes alone, so
// every line stays in the outer item and the inner item stays under it: GFM reads Bravo under the
// outer item, whose words are `outer`. `|` marks the caret before and after.
for (const [before, words, after, outer] of [
  ["- Alpha\n- |- Bravo", "Zed\n- Two", "- Alpha\n- Zed\n  - Two|\n  - Bravo", "Zed"],
  ["- Alpha\n- |- Bravo", "Zed\nMore", "- Alpha\n- Zed\n  More|\n  - Bravo", "Zed\nMore"],
  ["- Alpha\n- |- Bravo", "Zed\n\nFoo", "- Alpha\n- Zed\n\n  Foo|\n  - Bravo", "Zed"],
  ["> - |- Bravo", "Zed\n- Two", "> - Zed\n>   - Two|\n>   - Bravo", "Zed"],
  ["> - |- Bravo", "Zed\nMore", "> - Zed\n>   More|\n>   - Bravo", "Zed\nMore"],
  ["> - |- Bravo", "Zed\n\nFoo", "> - Zed\n>\n>   Foo|\n>   - Bravo", "Zed"],
] as const) {
  for (const way of ["pasted", "dropped"] as const) {
    test(`words of more than one line ${way} before the inner marker keep the inner item under the outer one: ${JSON.stringify(words)} in ${JSON.stringify(before)}`, () => {
      const field = markedBox(before);
      withListTyping(field, (commands) => {
        if (way === "pasted") insert(field, "insertFromPaste", words);
        else dropWords(field, words, field.selectionStart);
        expect(commands.map(([command]) => command)).toEqual(["insertText"]);
        expectMarked(field, after);
        expect(gfmItems(field.value).find(([text]) => text === "Bravo")).toEqual([
          "Bravo",
          outer,
          2,
          null,
        ]);
      });
    });
  }
}

// Words pasted or dropped there after empty lines go in as the words alone do, without those
// lines, the blanks on them, or the blanks that start the first line of words: an item's words
// cannot start with an empty line in Markdown, and the document editor reads a paste as Markdown,
// which drops them. Line breaks with no words, blanks around them too, stay the browser's own
// paste or drop. `|` marks the caret before and after, and the two ends of the selection the
// browser leaves over the words it dropped.
for (const [before, after] of [
  ["- Alpha\n|- - Bravo", "- Alpha\n- Zed|\n  - Bravo"],
  ["- Alpha\n- |- Bravo", "- Alpha\n- Zed|\n  - Bravo"],
  ["> - |- Bravo", "> - Zed|\n>   - Bravo"],
] as const) {
  for (const way of ["pasted", "dropped"] as const) {
    const put = (field: HTMLTextAreaElement, words: string) => {
      if (way === "pasted") insert(field, "insertFromPaste", words);
      else dropWords(field, words, field.selectionStart);
    };
    for (const words of ["Zed", "\nZed", " \n  Zed"] as const) {
      test(`words ${way} after empty lines at a line of two markers go in as the words alone do: ${JSON.stringify(words)} in ${JSON.stringify(before)}`, () => {
        const field = markedBox(before);
        withListTyping(field, (commands) => {
          put(field, words);
          expect(commands.map(([command]) => command)).toEqual(["insertText"]);
          expectMarked(field, after);
        });
      });
    }
    for (const words of ["\n", " \n "] as const) {
      test(`line breaks and blanks ${way} at a line of two markers stay the browser's own: ${JSON.stringify(words)} in ${JSON.stringify(before)}`, () => {
        const field = markedBox(before);
        withListTyping(field, (commands) => {
          put(field, words);
          expect(commands).toEqual([]);
          const selected = way === "pasted" ? `${words}|` : `|${words}|`;
          expectMarked(field, before.replace("|", selected));
        });
      });
    }
  }
}

// Firefox and Safari give a paste's words in its `dataTransfer`, with no `data`; they go on the
// outer item's line as Chrome's do.
test("words pasted before the inner marker from the paste's dataTransfer go on the outer item's line", () => {
  const field = markedBox("- |- Bravo");
  withListTyping(field, (commands) => {
    const dataTransfer = new DataTransfer();
    dataTransfer.setData("text/plain", "Zed");
    expect(typeInto(field, "", { dataTransfer, inputType: "insertFromPaste" })).toBe(true);
    expect(commands).toEqual([["insertText", "Zed\n  "]]);
    expect(field.value).toBe("- Zed\n  - Bravo");
  });
});

// The box reads a drop's words where the browser put them, whatever the selection was at the
// drop's `beforeinput`: words dropped at the start of a line of two markers, or before its inner
// marker, go on the outer item's line though the caret stood elsewhere, with one native insertText
// after the browser's own drop, and the caret ends after them. `|` marks the caret before the drop
// and after it, and `^` the place of the drop.
for (const [before, after] of [
  ["- Al|pha\n- ^- Bravo", "- Alpha\n- Zed|\n  - Bravo"],
  ["- Alpha\n^- - Bravo|", "- Alpha\n- Zed|\n  - Bravo"],
] as const) {
  test(`words dropped at a line of two markers go on the outer item's line wherever the caret stood: ${JSON.stringify(before)}`, () => {
    const field = markedBox(before.replace("^", ""));
    withListTyping(field, (commands) => {
      dropWords(field, "Zed", before.replace("|", "").indexOf("^"));
      expect(commands.map(([command]) => command)).toEqual(["insertText"]);
      expectMarked(field, after);
    });
  });
}

// Where the text alone allows more than one place for the dropped words, as `- ` dropped beside
// the markers of `- - Bravo` does at 8, 10 and 12, the selection the browser left over the dropped
// words, or a caret right after them, decides. At 8 or 10 the words stand before the inner marker
// and go on the outer item's line; at 12, after it, they stay the browser's own, and so do they
// where the selection names no such place.
for (const [left, made, after] of [
  [[10, 12], 1, "- Alpha\n- - \n  - Bravo"],
  [[12, 12], 1, "- Alpha\n- - \n  - Bravo"],
  [[8, 10], 1, "- Alpha\n- - \n  - Bravo"],
  [[12, 14], 0, "- Alpha\n- - - Bravo"],
  [[5, 5], 0, "- Alpha\n- - - Bravo"],
] as const) {
  test(`the browser's selection after a drop places words the text allows in more than one place: ${left.join("..")}`, () => {
    const field = markedBox("|- Alpha\n- - Bravo");
    withListTyping(field, (commands) => {
      expect(typeInto(field, "- ", { inputType: "insertFromDrop" })).toBe(false);
      field.setRangeText("- ", 10, 10);
      field.setSelectionRange(left[0], left[1]);
      field.dispatchEvent(new InputEvent("input", { data: "- ", inputType: "insertFromDrop" }));
      expect(commands).toHaveLength(made);
      expect(field.value).toBe(after);
    });
  });
}

// A drop stays as the browser dropped it where its words land elsewhere than a line of two
// markers, though the caret stood at one, where the browser changed the words, as by a space it
// adds, where the box lost the focus or another input came between the drop's `beforeinput` and
// its `input`, in a box that takes no typing, and where another listener took the drop.
for (const [state, written] of [
  ["elsewhere", "- Alpha\n- - BravoZed"],
  ["changed words", "- Alpha\n- Zed - Bravo"],
  ["blur", "- Alpha\n- Zed- Bravo"],
  ["another input", "- Alpha\n- Zed- Bravo"],
  ["readOnly", "- Alpha\n- Zed- Bravo"],
  ["taken", "- Alpha\n- - Bravo"],
] as const) {
  test(`a drop before the inner marker leaves ${state} as the browser dropped it`, () => {
    const field = markedBox("- Alpha\n- |- Bravo");
    field.readOnly = state === "readOnly";
    // Another listener of the box, ahead of list typing, that takes the drop.
    if (state === "taken") field.addEventListener("beforeinput", (event) => event.preventDefault());
    withListTyping(field, (commands) => {
      const taken = typeInto(field, "Zed", { inputType: "insertFromDrop" });
      expect(taken).toBe(state === "taken");
      if (state === "blur") field.dispatchEvent(new FocusEvent("blur"));
      if (state === "another input") typeInto(field, "", { inputType: "deleteContentBackward" });
      // The browser's own drop, which a taken drop does not make.
      if (!taken) {
        const at = state === "elsewhere" ? 17 : 10;
        field.setRangeText(state === "changed words" ? "Zed " : "Zed", at, at);
        field.dispatchEvent(new InputEvent("input", { data: "Zed", inputType: "insertFromDrop" }));
      }
      expect(commands).toEqual([]);
      expect(field.value).toBe(written);
    });
  });
}

// Typing there leaves alone an input of a box that takes no typing, of a composition, one another
// listener took, one over a selection, a typed or pasted one, a replacement, which puts its words
// in place of other words than the selection, and line breaks with no words, typed or pasted.
for (const [state, inputType, data] of [
  ["readOnly", "insertText", "Z"],
  ["disabled", "insertText", "Z"],
  ["held", "insertText", "Z"],
  ["composing", "insertText", "Z"],
  ["prevented", "insertText", "Z"],
  ["selection", "insertText", "Z"],
  ["selection", "insertFromPaste", "Zed"],
  ["replacement", "insertReplacementText", "Z"],
  ["line break", "insertText", "\n"],
  ["line break", "insertFromPaste", " \n\t "],
] as const) {
  test(`typing before the inner marker leaves ${state} input alone: ${inputType}`, () => {
    const marked = state === "selection" ? "- |- |Bravo" : "- |- Bravo";
    const field = markedBox(marked);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    // Another listener of the box, ahead of list typing, that takes the input.
    const take = (event: Event) => event.preventDefault();
    if (state === "prevented") field.addEventListener("beforeinput", take);
    withListTyping(field, (commands) => {
      expect(typeInto(field, data, { inputType, isComposing: state === "composing" })).toBe(
        state === "prevented"
      );
      expect(commands).toEqual([]);
      expectMarked(field, marked);
    });
  });
}

// A composition's words stay as the browser wrote them in a box that takes no typing, where the
// composition started over a selection or wrote no words, where the box lost the focus during it,
// and where the text it left is not the one it started from with its words at its caret, as when
// the input method wrote them in place of what stood before the caret.
for (const [state, written] of [
  ["readOnly", "- Zed- Bravo"],
  ["disabled", "- Zed- Bravo"],
  ["selection", "- ZedBravo"],
  ["empty", "- - Bravo"],
  ["blur", "- Zed- Bravo"],
  ["another text", "Zed- Bravo"],
] as const) {
  test(`a composition before the inner marker leaves ${state} alone`, () => {
    const field = markedBox(state === "selection" ? "- |- |Bravo" : "- |- Bravo");
    withListTyping(field, (commands) => {
      const data = state === "empty" ? "" : "Zed";
      compose(field, "compositionstart");
      if (state === "blur") field.dispatchEvent(new FocusEvent("blur"));
      field.readOnly = state === "readOnly";
      field.disabled = state === "disabled";
      // The browser writes the words in place of the selection, or in place of the words before
      // the caret.
      write(field, data, state === "another text" ? 0 : field.selectionStart);
      expect(field.value).toBe(written);
      compose(field, "compositionend", data);
      expect(commands).toEqual([]);
      expect(field.value).toBe(written);
    });
  });
}

// Words whose rewrite at a line of two markers would pass the box's maxLength do not land, whether
// the words alone fit or the browser cuts them there: a typed or pasted input is cancelled, as Tab
// past maxLength changes nothing, and words the browser has already written, by a drop or an
// input method, all of them or the part it kept, are taken back out, so the outer item's line
// never holds them as the browser wrote them, which Markdown reads as one item.
for (const room of [3, 2]) {
  for (const [way, made] of [
    ["insertText", 0],
    ["keys", 0],
    ["insertFromPaste", 0],
    ["insertFromDrop", 1],
    ["composition", 1],
  ] as const) {
    test(`${way} before the inner marker past the box's maxLength with room for ${room} characters leaves the text as it was`, () => {
      const field = markedBox("- Alpha\n- |- Bravo");
      field.maxLength = "- Alpha\n- - Bravo".length + room;
      withListTyping(field, (commands) => {
        WAYS[way](field);
        expect(commands).toHaveLength(made);
        expectMarked(field, "- Alpha\n- |- Bravo");
      });
    });
  }
}
