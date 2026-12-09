import { expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { EditorState, type ProseMirrorNode } from "@legion/proof-editor/testing";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { listTabEdit, listTypingEdit, textareaListInput } from "./textarea-list-tab";
import { applyEdit, standInExecCommand } from "./textarea-list-tab-fixture";

const engine = createHeadlessProof();

/** What the Proof editor holds and writes when `typed` is typed at the start of the first
 *  paragraph of the list item `index`, counted in document order, of `doc`: whether that
 *  paragraph was empty, and the Markdown the editor then writes. */
async function typeInItem(doc: ProseMirrorNode, index: number, typed: string) {
  const proof = await engine;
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
  const state = EditorState.create({ doc, schema: proof.schema });
  const saved = proof.serializeMarkdown(state.apply(state.tr.insertText(typed, found.at)).doc);
  return { empty: found.empty, saved };
}

/** `typeInItem` in the document the Proof editor opens `markdown` as. */
async function editorTyping(markdown: string, index: number, typed: string) {
  return typeInItem((await engine).parseMarkdown(markdown), index, typed);
}

/** `typeInItem` in the document the Proof editor opens `markdown` as after its Tab on the list
 *  item `index`, counted in document order. The item before it ends with no sublist, so Tab
 *  (`sinkListItem`) puts the item, with all it holds, in a new list of its own list's kind at the
 *  end of that item, which keeps every item's place in document order. */
async function editorTabTyping(markdown: string, index: number, typed: string) {
  const proof = await engine;
  const doc = proof.parseMarkdown(markdown);
  let seen = 0;
  let found: { at: number; item: number; list: ProseMirrorNode } | undefined;
  doc.descendants((node, position, parent, item) => {
    if (found !== undefined) return false;
    if (node.type.name !== "list_item" || seen++ !== index) return true;
    if (parent !== null) found = { at: doc.resolve(position).before(), item, list: parent };
    return false;
  });
  if (found === undefined || found.item === 0) throw new Error(`No list item ${index} to sink`);
  const { at, item, list } = found;
  const previous = list.child(item - 1);
  if (previous.lastChild?.type === list.type) throw new Error(`Item ${index - 1} ends with a list`);
  const sublist = list.type.create(null, list.child(item));
  const items: ProseMirrorNode[] = [];
  list.forEach((child, _offset, place) => {
    if (place === item - 1) items.push(previous.copy(previous.content.addToEnd(sublist)));
    else if (place !== item) items.push(child);
  });
  const state = EditorState.create({ doc, schema: proof.schema });
  const tabbed = state.tr.replaceWith(at, at + list.nodeSize, list.type.create(list.attrs, items));
  return typeInItem(tabbed.doc, index, typed);
}

/** `text` with `edit` made to it, and where the caret then stands. */
function applyTyping(
  text: string,
  edit: {
    readonly start: number;
    readonly end: number;
    readonly text: string;
    readonly caret: number;
  }
) {
  return { caret: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
}

// On a line of two markers the outer item's content opens with its sublist, and the document
// editor holds an empty paragraph before that sublist, where the caret at the start of the outer
// item's words, right before the inner marker, stands. Words typed there go into that paragraph,
// so the box writes them on the outer item's line and moves the inner marker to a line of its own
// at the outer item's content column, inside the line's quotes; the caret ends after them. Where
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
  ["-\t|- Bravo", 0, "-\tZed\n    - Bravo"],
  ["- Alpha\n  - |- Bravo", 1, "- Alpha\n  - Zed\n    - Bravo"],
  ["- |- Bravo\n  - Charlie\n- Delta", 0, "- Zed\n  - Bravo\n  - Charlie\n- Delta"],
  ["- |- ", 0, "- Zed\n\n  - "],
  ["- |-", 0, "- Zed\n\n  -"],
  ["> - |- ", 0, "> - Zed\n>\n>   - "],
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
    expect(applyTyping(text, edit)).toEqual({ caret: caret + 3, text: after });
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
    expect(applyTyping(text, edit)).toEqual({ caret: to, text: typed });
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
      expect(applyEdit(seed, tab)).toBe(text);
      expect(tab.map(caret)).toBe(place);
      const edit = listTypingEdit(text, tab.map(caret), "Zed");
      expect(edit).toBeDefined();
      if (edit === undefined) throw new Error("No typing edit");
      expect(applyTyping(text, edit)).toEqual(after);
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
    const editor = await editorTabTyping(seed, 1, "Zed");
    expect(editor.empty).toBe(true);
    expect(gfmItems(editor.saved)).toEqual(items);
  });
}

// Anywhere else typing is the browser's own: in or after the inner marker, in the inner item's
// words, on a line of one marker, its start included, on a task's line, whose box GFM reads as the
// outer item's and whose words then hold the dash, its start included, on a line of three dashes,
// which is a rule, under an item's words too, and in code. A dash that CommonMark reads as an
// item's words stays words where no blank follows it, as a dash typed as a word reads, after a
// task's box, and where the item stands in no other item. Where the editor has a place there, the
// start of an item's first paragraph, the box's own typing writes what GFM reads as the Markdown
// the editor writes after the same typing; `item` counts that item in document order, or is null,
// as where the browser types before a marker and the editor at the start of its item's words.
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
  ["- Alpha\n  - |-\n- Charlie", 1],
  ["- Alpha\n  - [ ] |- \n- Charlie", 1],
  ["Para\n- |- ", 0],
  ["> Para\n> - |- ", 0],
] as const) {
  test(`typing stays the browser's own: ${JSON.stringify(before)}`, async () => {
    const caret = before.indexOf("|");
    const text = before.replace("|", "");
    expect(listTypingEdit(text, caret, "Zed")).toBeUndefined();
    if (item === null) return;
    const typed = `${text.slice(0, caret)}Zed${text.slice(caret)}`;
    expect(gfmItems(typed)).toEqual(gfmItems((await editorTyping(text, item, "Zed")).saved));
  });
}

// A blank, a tab or a line break typed before the inner marker stays the browser's own: a blank
// widens the outer marker's padding, so the sublist stays the outer item's first block and the
// next words typed at the start of its words still go on its line.
for (const data of [" ", "\t", "\n", ""] as const) {
  test(`typing ${JSON.stringify(data)} before the inner marker stays the browser's own`, () => {
    expect(listTypingEdit("- - Bravo", 2, data)).toBeUndefined();
  });
}
test("after a typed blank the words typed at the start of the outer item's words still go on its line", () => {
  expect(listTypingEdit("-  - Bravo", 3, "Zed")).toEqual({
    caret: 6,
    end: 3,
    start: 3,
    text: "Zed\n   ",
  });
});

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

// The first character typed there, or before the outer item's words on their line, goes in at the
// start of those words, with the inner marker's new line and indent, as one native insertText, and
// the box takes it in place of the browser's own typing; the command's own `beforeinput` is the
// command's and is not taken again. The caret then stands after the typed character, where the
// next characters are the browser's own typing. `|` marks the caret before and after the typing.
for (const [before, command, after] of [
  ["- Alpha\n|- - Bravo", "Z\n  ", "- Alpha\n- Z|\n  - Bravo"],
  ["- Alpha\n-| - Bravo", "Z\n  ", "- Alpha\n- Z|\n  - Bravo"],
  ["- Alpha\n- |- Bravo", "Z\n  ", "- Alpha\n- Z|\n  - Bravo"],
  ["|> 1. - Bravo", "Z\n>    ", "> 1. Z|\n>    - Bravo"],
] as const) {
  test(`typing before the inner marker makes one insertText and leaves the caret after the typed words: ${JSON.stringify(before)}`, () => {
    const field = document.createElement("textarea");
    field.value = before.replace("|", "");
    field.setSelectionRange(before.indexOf("|"), before.indexOf("|"));
    const listInput = (event: InputEvent) => textareaListInput(event, field);
    field.addEventListener("beforeinput", listInput);
    const { commands, restore } = standInExecCommand(field);
    try {
      expect(typeInto(field, "Z")).toBe(true);
      expect(commands).toEqual([["insertText", command]]);
      expect(field.value).toBe(after.replace("|", ""));
      expect([field.selectionStart, field.selectionEnd]).toEqual([
        after.indexOf("|"),
        after.indexOf("|"),
      ]);
      expect(typeInto(field, "e")).toBe(false);
      expect(commands).toHaveLength(1);
    } finally {
      restore();
      field.removeEventListener("beforeinput", listInput);
    }
  });
}

// Typing there leaves alone an input of a box that takes no typing, of a composition, one another
// listener took, one over a selection, an input of another kind, a typed blank, and one the box's
// maxLength would cut, which the browser's own typing cuts to what fits.
for (const state of [
  "readOnly",
  "disabled",
  "held",
  "composing",
  "prevented",
  "selection",
  "paste",
  "blank",
  "maxLength",
] as const) {
  test(`typing before the inner marker leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- - Bravo";
    field.setSelectionRange(2, state === "selection" ? 4 : 2);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "maxLength") field.maxLength = "- - Bravo".length + 3;
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new InputEvent("beforeinput", {
      cancelable: true,
      data: state === "blank" ? " " : "Z",
      inputType: state === "paste" ? "insertFromPaste" : "insertText",
      isComposing: state === "composing",
    });
    if (state === "prevented") event.preventDefault();
    const { commands, restore } = standInExecCommand(field);
    try {
      expect(textareaListInput(event, field)).toBe(false);
      expect(event.defaultPrevented).toBe(state === "prevented");
      expect(commands).toEqual([]);
      expect(field.value).toBe("- - Bravo");
      expect([field.selectionStart, field.selectionEnd]).toEqual([
        2,
        state === "selection" ? 4 : 2,
      ]);
    } finally {
      restore();
    }
  });
}
