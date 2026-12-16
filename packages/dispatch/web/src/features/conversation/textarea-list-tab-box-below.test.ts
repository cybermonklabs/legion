/**
 * Tab and Shift+Tab on an item whose words open with a task's box on the line after its marker:
 * GFM reads that box as the item's task box only where nothing follows the marker, so a key keeps
 * the box words where a blank follows the marker, and the task where nothing does, as the editor
 * holds the item.
 */

import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { type MarkdownNode, paragraphWords } from "../../__tests__/markdown-list-items";
import { applyEdit, editorTab, type Place } from "./textarea-list-fixture";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";

/** A node of the tree GFM with task items and footnotes reads, with a list's kind and a task's
 *  box. */
interface TaskListNode extends MarkdownNode {
  readonly ordered?: boolean | null;
  readonly checked?: boolean | null;
  readonly children?: readonly TaskListNode[];
}

/** The blocks of `markdown` as GFM with task items and footnotes reads them: each list as its kind
 *  with its items, each item as its task's box, or none, and its blocks; a quote or a footnote's
 *  definition as its blocks; a paragraph as its words. */
function tasks(markdown: string): unknown[] {
  const show = (node: TaskListNode): unknown[] =>
    (node.children ?? []).map((block) => {
      if (block.type === "paragraph") return paragraphWords(block);
      if (block.type === "listItem") return { box: block.checked ?? null, blocks: show(block) };
      return { [block.type === "list" && block.ordered ? "numbered" : block.type]: show(block) };
    });
  return show(
    fromMarkdown(markdown, {
      extensions: [gfmFootnote(), gfmTaskListItem()],
      mdastExtensions: [gfmFootnoteFromMarkdown(), gfmTaskListItemFromMarkdown()],
    })
  );
}

// A blank after the marker leaves a box on the next line words: Tab or Shift+Tab that puts those
// words on the marker line, after the paragraph above, writes the box's `[` with a backslash, as
// the editor writes it. Where nothing follows the marker, the box is the item's task's, and a key
// that moves the marker line writes no space after the marker, which would make the box words.
// Where the box already reads alike either way, the key writes as it did. `place` is where the
// caret stands in the editor, by the words of the paragraph that holds it there.
for (const [before, outdent, caret, place, after] of [
  ["- a\n- \n  [x] q", false, "- a\n- \n  [x] ".length, ["[x] q", 4], "- a\n  - \\[x] q"],
  ["- a\n- \n  [ ] q", false, "- a\n- \n  [ ] ".length, ["[ ] q", 4], "- a\n  - \\[ ] q"],
  ["- a\n- \n  [X] q", false, "- a\n- \n  [X] ".length, ["[X] q", 4], "- a\n  - \\[X] q"],
  ["1. a\n2. \n   [x] q", false, "1. a\n2. \n   [x] ".length, ["[x] q", 4], "1. a\n   1. \\[x] q"],
  [
    "> - a\n> - \n>   [x] q",
    false,
    "> - a\n> - \n>   [x] ".length,
    ["[x] q", 4],
    "> - a\n>   - \\[x] q",
  ],
  [
    "[^1]: - a\n    - \n      [x] q",
    false,
    "[^1]: - a\n    - \n      [x] ".length,
    ["[x] q", 4],
    "[^1]: - a\n      - \\[x] q",
  ],
  ["- a\n  - b\n  - \n    [x] q", true, "- a\n  - b".length - 1, ["b", 0], "- a\n- b\n  - \\[x] q"],
  [
    "- a\n  - b\n  -\n    [x] q",
    true,
    "- a\n  - b\n  -\n    [x] ".length,
    ["q", 0],
    "- a\n  - b\n-\n  [x] q",
  ],
  [
    "- a\n  - b\n  -\n    [ ] q",
    true,
    "- a\n  - b\n  -\n    [ ] ".length,
    ["q", 0],
    "- a\n  - b\n-\n  [ ] q",
  ],
  [
    "> - a\n>   - b\n>   -\n>     [x] q",
    true,
    "> - a\n>   - b\n>   -\n>     [x] ".length,
    ["q", 0],
    "> - a\n>   - b\n> -\n>   [x] q",
  ],
  [
    "- a\n  - b\n  -\n    [x] q\n  - c",
    true,
    "- a\n  - b\n  -\n    [x] ".length,
    ["q", 0],
    "- a\n  - b\n-\n  [x] q\n  - c",
  ],
  [
    "- a\n  - x\n-\n  [x] q",
    false,
    "- a\n  - x\n-\n  [x] ".length,
    ["q", 0],
    "- a\n  - x\n  -\n    [x] q",
  ],
  [
    "- a\n  - x\n-\n  [ ] q",
    false,
    "- a\n  - x\n-\n  [ ] ".length,
    ["q", 0],
    "- a\n  - x\n  -\n    [ ] q",
  ],
  ["- a\n-\n  [ ] q", false, "- a\n-\n  [ ] ".length, ["q", 0], "- a\n  - [ ] q"],
  ["- a\n  - b\n  -\n    [x] q", true, "- a\n  - b".length - 1, ["b", 0], "- a\n- b\n  - [x] q"],
  ["- a\n- b\n-\n  [x] q", false, "- a\n- b\n-\n  [x] ".length, ["q", 0], "- a\n- b\n  - [x] q"],
  [
    "- a\n  - b\n  - \n    [x] q",
    true,
    "- a\n  - b\n  - \n    [x] ".length,
    ["[x] q", 4],
    "- a\n  - b\n- \n  [x] q",
  ],
  ["- a\n- [x]\n  q", false, "- a\n- [x]\n  ".length, ["q", 0], "- a\n  - [x] q"],
  ["- a\n- [X]\n  q", false, "- a\n- [X]\n  ".length, ["q", 0], "- a\n  - [X] q"],
] satisfies readonly (readonly [string, boolean, number, Place, string])[]) {
  test(`${outdent ? "Shift+Tab" : "Tab"} keeps the task state GFM reads for words that open below the marker: ${JSON.stringify(before)}`, async () => {
    const edit = listTabEdit(before, caret, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    const editor = await editorTab(before, outdent, place);
    if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
    expect(tasks(moved)).toEqual(tasks(editor));
  });
}

// Every caret in the item's marker line, or before its box, moves the item as one in its words
// does, and stands where the editor's does, at the start of the words, before the backslash.
for (const caret of ["- a\n".length, "- a\n- ".length, "- a\n- \n  ".length]) {
  test(`Tab from a caret before words that open below a blank marker line keeps their box words: ${caret}`, () => {
    const text = "- a\n- \n  [x] q";
    const edit = listTabEdit(text, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(text, edit)).toBe("- a\n  - \\[x] q");
    expect(edit.map(caret)).toBe("- a\n  - ".length);
  });
}

test("Shift+Tab over a selection of words below a bare marker keeps their task", async () => {
  const text = "- a\n  - b\n  -\n    [x] q";
  const from = text.indexOf("[x] q");
  const edit = listSelectionTabEdit(text, from, from + "[x] q".length, true);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  expect(moved).toBe("- a\n  - b\n-\n  [x] q");
  const editor = await editorTab(text, true, ["q", 0], ["q", 1]);
  if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
  expect(tasks(moved)).toEqual(tasks(editor));
});

// A box alone below a bare marker, with no words after it, is no task GFM reads, but words: Tab
// then writes the space after the marker it moves, as for any bare marker, wherever
// the caret stands on the marker line, and GFM reads the same words.
for (const caret of [16, 17]) {
  test(`Tab writes the space after a bare marker over a box alone: at ${caret}`, () => {
    const text = "- Al0x\n  - Xx2x\n-\n  [x]";
    const edit = listTabEdit(text, caret, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(text, edit);
    expect(moved).toBe("- Al0x\n  - Xx2x\n  - \n    [x]");
    expect(tasks(moved)).toEqual(tasks("- Al0x\n  - Xx2x\n  -\n    [x]"));
  });
}
