import { expect, test } from "bun:test";

import { changesNothing } from "./textarea-list-edits";
import { applyEdit, editorTab } from "./textarea-list-fixture";
import { listSelectionTabEdit } from "./textarea-list-tab";

// A footnote's definition holds the list indented under it, as Dispatch's reading of a stored body
// and the editor read it, so Tab moves an item of that list, and Shift+Tab on its first item
// changes nothing, as the editor's own keys do.
test("Tab moves an item of a list inside a footnote's definition, as the editor does", async () => {
  const text = "[^1]: Note\n\n    - a\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, false);
  expect(edit === undefined ? undefined : applyEdit(text, edit)).toBe(
    "[^1]: Note\n\n    - a\n      - b"
  );
  expect(await editorTab(text, false, ["b", 0])).toBe("[^1]: Note\n\n    * a\n      * b\n");
});

// On a definition's first line its label stands before the list as a quote's `>` does, so its
// items read at the same column there and on the later lines, and Tab moves the second.
test("Tab moves an item of a list that opens on a footnote's first line, as the editor does", async () => {
  const text = "[^1]: - a\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, false);
  expect(edit === undefined ? undefined : applyEdit(text, edit)).toBe("[^1]: - a\n      - b");
  expect(await editorTab(text, false, ["b", 0])).toBe("[^1]: * a\n      * b\n");
});

test("Shift+Tab on the first item of a footnote's list changes nothing, as the editor does", async () => {
  const text = "- a\n[^1]: x\n    - b";
  const edit = listSelectionTabEdit(text, text.length, text.length, true);
  expect(edit !== undefined && changesNothing(edit)).toBe(true);
  expect(await editorTab(text, true, ["b", 0])).toBe("kept");
});

// YAML front matter at a text's start is one block, as Dispatch's stored reading and the editor
// read it, so a marker inside it starts no list item, and Tab there is the browser's own.
test("Tab on a line of front matter is no list key", async () => {
  const text = "---\n- a\n- b\n---\nbody";
  const caret = text.indexOf("b\n---");
  expect(listSelectionTabEdit(text, caret + 1, caret + 1, false)).toBeUndefined();
  await expect(editorTab(text, false, ["b", 0])).rejects.toThrow("No paragraph holds b");
});
