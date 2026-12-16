import { expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { EditorState, listTabTransaction, TextSelection } from "@legion/proof-editor/testing";

import { changesNothing } from "./textarea-list-edits";
import { applyEdit } from "./textarea-list-fixture";
import { listSelectionTabEdit } from "./textarea-list-tab";

const engine = createHeadlessProof();

/** The Markdown the Proof editor writes after its own Tab, or Shift+Tab where `outdent`, with the
 *  caret at the start of the paragraph `words`; undefined where its key changes nothing. */
async function editorTab(markdown: string, words: string, outdent: boolean) {
  const proof = await engine;
  const doc = proof.parseMarkdown(markdown);
  let at: number | undefined;
  doc.descendants((node, position) => {
    if (at !== undefined) return false;
    if (node.type.name === "paragraph" && node.textContent === words) at = position + 1;
    return true;
  });
  if (at === undefined) return undefined;
  const state = EditorState.create({
    doc,
    schema: proof.schema,
    selection: TextSelection.create(doc, at),
  });
  const moved = listTabTransaction(state, outdent);
  return moved?.docChanged ? proof.serializeMarkdown(moved.doc) : undefined;
}

// A footnote's definition holds the list indented under it, as Dispatch's reading of a stored body
// and the editor read it, so Tab moves an item of that list, and Shift+Tab on its first item
// changes nothing, as the editor's own keys do.
test("Tab moves an item of a list inside a footnote's definition, as the editor does", async () => {
  const text = "[^1]: Note\n\n    - a\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, false);
  expect(edit === undefined ? undefined : applyEdit(text, edit)).toBe(
    "[^1]: Note\n\n    - a\n      - b"
  );
  expect(await editorTab(text, "b", false)).toBe("[^1]: Note\n\n    * a\n      * b\n");
});

test("Shift+Tab on the first item of a footnote's list changes nothing, as the editor does", async () => {
  const text = "- a\n[^1]: x\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, true);
  expect(edit !== undefined && changesNothing(edit)).toBe(true);
  expect(await editorTab(text, "b", true)).toBeUndefined();
});

// YAML front matter at a text's start is one block, as Dispatch's stored reading and the editor
// read it, so a marker inside it starts no list item, and Tab there is the browser's own.
test("Tab on a line of front matter is no list key", async () => {
  const text = "---\n- a\n- b\n---\nbody";
  const caret = text.indexOf("b\n---");
  expect(listSelectionTabEdit(text, caret + 1, caret + 1, false)).toBeUndefined();
  expect(await editorTab(text, "b", false)).toBeUndefined();
});
