import { expect, test } from "bun:test";

import { listNewlineEdit } from "./textarea-list-newline";

/** `units` units of a line of words, a line of markers one column in that no item holds in, and
 *  a line of markers four columns in, under `* a`, then `- Last`: Dispatch's reading and the box's
 *  part the units into lists in turn, so the last unit's ` - - ` item reads otherwise in the two
 *  readings where the units are odd in number. */
function cascade(units: number): string {
  return `* a\n${Array.from({ length: units }, () => "  b\n - - \n    * -").join("\n")}\n- Last`;
}

// Enter at the end of `- Last` adds an item to the list that holds the last unit's item, which the
// key leaves as it was: Dispatch read that item otherwise than the box before the key, just as it
// does after, so check 2 has no difference of the key's to refuse.
test("Enter after an item Dispatch already read otherwise writes a new item", () => {
  const text = cascade(3);
  expect(listNewlineEdit(text, text.length)).toEqual({
    caret: text.length + 3,
    end: text.length,
    start: text.length,
    text: "\n- ",
  });
});

test("Enter after an even cascade, which both readers read alike, writes a new item", () => {
  const text = cascade(2);
  expect(listNewlineEdit(text, text.length)).toEqual({
    caret: text.length + 3,
    end: text.length,
    start: text.length,
    text: "\n- ",
  });
});

// A split inside the last unit's line of markers four columns in writes into that item, so
// Dispatch's reading of it after the key is the key's to compare, and check 2 still refuses it.
test("a split that rewrites an item Dispatch reads otherwise is still refused by check 2", () => {
  const text = cascade(3);
  const caret = text.indexOf("    * -", text.lastIndexOf(" - - ")) + 3;
  expect(() => listNewlineEdit(text, caret)).toThrow("check 2, Dispatch reads the paragraph at 47");
});
