import { expect, test } from "bun:test";

import { changesNothing } from "./textarea-list-edits";
import { editorTab, pressedNewline } from "./textarea-list-fixture";
import { listSelectionTabEdit } from "./textarea-list-tab";

// Where an item's marker line opens with a quote that holds a footnote's definition with a list on
// its first line, the line is no list item line of that item, as for any quote there, but one of
// the definition's first item: every caret on it, before the label too, stands in that item. The
// newline key there puts an empty item above it, in the definition, as the editor's Enter does at
// the start of its words. `|` marks the caret after the key.
for (const [before, at, after] of [
  ["- > [^1]: - a\n", 0, "- > [^1]: - \n  >     - |a\n"],
  ["- > [^1]: - a\n", 2, "- > [^1]: - \n  >     - |a\n"],
  ["- > [^1]: - a\n  >     - b\n", 0, "- > [^1]: - \n  >     - |a\n  >     - b\n"],
  ["- > [^1]: - a\n  >       - b\n", 0, "- > [^1]: - \n  >     - |a\n  >       - b\n"],
  ["- > [^1]: 1. a\n", 0, "- > [^1]: 1. \n  >     2. |a\n"],
  ["- > [^1]: 1. a\n  >     2. b\n", 0, "- > [^1]: 1. \n  >     2. |a\n  >     2. b\n"],
] as const) {
  test(`the newline key before a quoted footnote's label on an item's marker line splits the definition's item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// Tab and Shift+Tab at that line's start act on the definition's first item too, which neither
// moves, as the editor's keys leave it.
for (const [text, outdent, at] of [
  ["- x\n- > [^1]: - a\n", false, 4],
  ["- x\n  - > [^1]: - a\n", true, 4],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} at the start of a quoted footnote's line in an item moves no item: ${JSON.stringify(text)} at ${at}`, async () => {
    const edit = listSelectionTabEdit(text, at, at, outdent);
    expect(edit !== undefined && changesNothing(edit)).toBe(true);
    expect(await editorTab(text, outdent, ["a", 0])).toBe("kept");
  });
}
