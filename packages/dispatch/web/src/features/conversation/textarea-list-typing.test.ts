import { expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { EditorState } from "@legion/proof-editor/testing";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { listTypingEdit, textareaListInput } from "./textarea-list-tab";
import { standInExecCommand } from "./textarea-list-tab-fixture";

const engine = createHeadlessProof();

/** What the Proof editor holds and writes when `typed` is typed at the start of the first
 *  paragraph of the list item `index`, counted in document order, of the document `markdown`
 *  opens as: whether that paragraph was empty, and the Markdown the editor then writes. */
async function editorTyping(markdown: string, index: number, typed: string) {
  const proof = await engine;
  const doc = proof.parseMarkdown(markdown);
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

// Anywhere else typing is the browser's own: in or after the inner marker, in the inner item's
// words, on a line of one marker, its start included, on a task's line, whose box GFM reads as the
// outer item's and whose words then hold the dash, its start included, on a line of three dashes,
// which is a rule, and in code. Where the editor has a place there, the start of an item's first
// paragraph, the box's own typing writes what GFM reads as the Markdown the editor writes after
// the same typing; `item` counts that item in document order, or is null, as where the browser
// types before a marker and the editor at the start of its item's words.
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
  ["```\n- |- Bravo", null],
  ["```\n|- - Bravo", null],
  ["    - |- Bravo", null],
  ["|    - - Bravo", null],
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
