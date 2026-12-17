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

/** `text` with each line in a quote. */
function quoted(text: string): string {
  return text
    .split("\n")
    .map((line) => `> ${line}`)
    .join("\n");
}

/** `text` as a footnote's definition: its first line after the label, each later one four columns
 *  in. */
function defined(text: string): string {
  return text
    .split("\n")
    .map((line, index) => (index === 0 ? `[^1]: ${line}` : `    ${line}`))
    .join("\n");
}

// A bare marker whose item's task box opens the next line keeps no space after it wherever the
// key moves its line: also where a moved item holds it, at any depth, in a quote and in a
// footnote's definition, as the editor keeps the task. A blank after the marker, a box on the
// marker line, a taken-in item and a list after the old list move as they did.
for (const [plain, outdent, moved] of [
  [
    "- Pa0x\n- Al0x\n  - Br1x\n  -\n    [x] Qu9x",
    false,
    "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [x] Qu9x",
  ],
  [
    "- Pa0x\n- Al0x\n  - Br1x\n  -\n    [X] Qu9x",
    false,
    "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [X] Qu9x",
  ],
  [
    "- Pa0x\n- Al0x\n  - Br1x\n  -\n    [x]\n    Qu9x",
    false,
    "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [x]\n      Qu9x",
  ],
  [
    "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [x] Qu9x",
    true,
    "- Pa0x\n- Al0x\n  - Br1x\n  -\n    [x] Qu9x",
  ],
  [
    "1. Pa0x\n2. Al0x\n   1. Br1x\n   2.\n      [x] Qu9x",
    false,
    "1. Pa0x\n   1. Al0x\n      1. Br1x\n      2.\n         [x] Qu9x",
  ],
  [
    "1. Pa0x\n   1. Al0x\n      1. Br1x\n      2.\n         [ ] Qu9x",
    true,
    "1. Pa0x\n2. Al0x\n   1. Br1x\n   2.\n      [ ] Qu9x",
  ],
  [
    "- Pa1x\n  - Pa0x\n    - Al0x\n      - Br1x\n      -\n        [x] Qu9x",
    true,
    "- Pa1x\n  - Pa0x\n  - Al0x\n    - Br1x\n    -\n      [x] Qu9x",
  ],
  [
    "- Pa0x\n- Al0x\n  - Br1x\n  - \n    [x] Qu9x",
    false,
    "- Pa0x\n  - Al0x\n    - Br1x\n    - \n      [x] Qu9x",
  ],
  ["- Pa0x\n- Al0x\n  - Br1x\n  - [x] Qu9x", false, "- Pa0x\n  - Al0x\n    - Br1x\n    - [x] Qu9x"],
] as const) {
  for (const holder of [(text: string) => text, quoted, defined]) {
    const before = holder(plain);
    test(`${outdent ? "Shift+Tab" : "Tab"} keeps the task of a held item's box below its bare marker: ${JSON.stringify(before)}`, async () => {
      const edit = listTabEdit(before, before.indexOf("Al0x") + 1, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      const after = applyEdit(before, edit);
      expect(after).toBe(holder(moved));
      const editor = await editorTab(before, outdent, ["Al0x", 1]);
      if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
      expect(tasks(after)).toEqual(tasks(editor));
    });
  }
}

for (const [before, outdent, words, after] of [
  [
    "- Pa0x\n  - Br1x\n  - Ch3x\n  -\n    [x] Qu9x",
    true,
    "Br1x",
    "- Pa0x\n- Br1x\n  - Ch3x\n  -\n    [x] Qu9x",
  ],
  [
    "- Pa0x\n  - Br1x\n  + Ot5x\n  +\n    [x] Qu9x",
    true,
    "Br1x",
    "- Pa0x\n- Br1x\n  + Ot5x\n  +\n    [x] Qu9x",
  ],
] as const) {
  test(`Shift+Tab keeps the task of a taken-in item's box below its bare marker: ${JSON.stringify(before)}`, async () => {
    const edit = listTabEdit(before, before.indexOf(words) + 1, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
    const editor = await editorTab(before, outdent, [words, 1]);
    if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
    expect(tasks(after)).toEqual(tasks(editor));
  });
}

for (const [before, outdent, after] of [
  [
    "- Pa0x\n- Al0x\n  - Br1x\n  -\n    [x] Qu9x",
    false,
    "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [x] Qu9x",
  ],
  [
    "- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [x] Qu9x",
    true,
    "- Pa0x\n- Al0x\n  - Br1x\n  -\n    [x] Qu9x",
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} over a selection keeps the task of a held item's box below its bare marker: ${JSON.stringify(before)}`, () => {
    const from = before.indexOf("Al0x") + 1;
    const edit = listSelectionTabEdit(before, from, before.indexOf("Qu9x") + 2, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
  });
}

// On a line of only markers right under an item's words, the box reads an empty item that holds a
// task where GFM and the editor read the words of one paragraph (`paragraph`, the editor's); the
// key keeps that marker bare too, which reads as the editor's paragraph, its soft line breaks as
// spaces.
for (const [before, outdent, paragraph, after] of [
  [
    "- W0x\n- W1x\n  *\n    [ ] W3x",
    false,
    "W1x * [ ] W3x",
    "- W0x\n  - W1x\n    *\n      [ ] W3x",
  ],
  ["- W0x\n  - W1x\n    *\n      [x] W3x", true, "W1x * [x] W3x", "- W0x\n- W1x\n  *\n    [x] W3x"],
  [
    "- W0x\n-\n  [ ] W2x\n  *\n    [ ] W3x",
    false,
    "W2x * [ ] W3x",
    "- W0x\n  - [ ] W2x\n    *\n      [ ] W3x",
  ],
  [
    "- W0x\n- [ ] W2x\n  *\n    [ ] W3x",
    false,
    "W2x * [ ] W3x",
    "- W0x\n  - [ ] W2x\n    *\n      [ ] W3x",
  ],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} keeps a bare marker under an item's words bare: ${JSON.stringify(before)}`, async () => {
    const edit = listTabEdit(before, before.indexOf(paragraph.slice(0, 3)) + 1, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    const editor = await editorTab(before, outdent, [paragraph, 1]);
    if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
    const oneLine = (markdown: string) => JSON.stringify(tasks(markdown)).replace(/\\n/g, " ");
    expect(oneLine(moved)).toBe(oneLine(editor));
  });
}

// A `[\t]` box is GFM's box only where its tab is one column wide: one that opens an item's words
// on the line after its marker, words at its column there or after a blank after the marker, and
// that a join puts on the marker line at a column that makes it a box, takes the backslash by the
// column the box then stands at, keeping the box's bytes, as the editor keeps it words.
for (const [before, place, after] of [
  ["1. Al0x\n2. \n   [\t] Qu9x", ["[\t] Qu9x", 5], "1. Al0x\n   1. \\[\t] Qu9x"],
  ["> - Al0x\n> - \n>   [\t] Qu9x", ["[\t] Qu9x", 5], "> - Al0x\n>   - \\[\t] Qu9x"],
  [
    "- Pa0x\n  - Al0x\n  - \n    [\t] Qu9x",
    ["[\t] Qu9x", 5],
    "- Pa0x\n  - Al0x\n    - \\[\t] Qu9x",
  ],
  ["1. Al0x\n2.\n   [\t] Qu9x", ["[\t] Qu9x", 5], "1. Al0x\n   1. \\[\t] Qu9x"],
  ["- Pa0x\n  - Al0x\n  -\n    [\t] Qu9x", ["[\t] Qu9x", 5], "- Pa0x\n  - Al0x\n    - \\[\t] Qu9x"],
  ["> - Al0x\n> -\n>   [\t] Qu9x", ["[\t] Qu9x", 5], "> - Al0x\n>   - \\[\t] Qu9x"],
  [
    "[^1]: - Pa0x\n      - Al0x\n      -\n        [\t] Qu9x",
    ["[\t] Qu9x", 5],
    "[^1]: - Pa0x\n      - Al0x\n        - \\[\t] Qu9x",
  ],
  [
    "[^1]: 1. Al0x\n    2.\n       [\t] Qu9x",
    ["[\t] Qu9x", 5],
    "[^1]: 1. Al0x\n       1. \\[\t] Qu9x",
  ],
] satisfies readonly (readonly [string, Place, string])[]) {
  test(`Tab keeps a tab box words where a join puts it at a column that makes it a box: ${JSON.stringify(before)}`, async () => {
    const edit = listTabEdit(before, before.indexOf("Qu9x") + 1, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    const editor = await editorTab(before, false, place);
    if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
    expect(tasks(moved)).toEqual(tasks(editor));
  });
}

// Words that open with a `[\t]` box on an item's marker line, the moved item's own or those of an
// item it holds, take the backslash where Tab or Shift+Tab moves them to a column where the box's
// tab is one column wide, keeping the box's bytes, as the editor keeps them words.
for (const [before, outdent, words, after] of [
  ["- Al0x\n  - [\t] Qu9x", true, "Qu9x", "- Al0x\n- \\[\t] Qu9x"],
  ["1. Al0x\n2. [\t] Qu9x", false, "Qu9x", "1. Al0x\n   1. \\[\t] Qu9x"],
  ["- Al0x\n- Br1x\n  - [\t] Qu9x", false, "Br1x", "- Al0x\n  - Br1x\n    - \\[\t] Qu9x"],
  ["> - Al0x\n> - [\t] Qu9x", false, "Qu9x", "> - Al0x\n>   - \\[\t] Qu9x"],
  [
    "> - Al0x\n>   - Br1x\n>     - [\t] Qu9x",
    true,
    "Qu9x",
    "> - Al0x\n>   - Br1x\n>   - \\[\t] Qu9x",
  ],
  [
    "> - Al0x\n>   - Br1x\n>     - [\t] Qu9x",
    true,
    "Br1x",
    "> - Al0x\n> - Br1x\n>   - \\[\t] Qu9x",
  ],
  ["[^1]: - Al0x\n      - [\t] Qu9x", true, "Qu9x", "[^1]: - Al0x\n    - \\[\t] Qu9x"],
  [
    "[^1]: - Al0x\n    - Br1x\n      - [\t] Qu9x",
    false,
    "Br1x",
    "[^1]: - Al0x\n      - Br1x\n        - \\[\t] Qu9x",
  ],
  ["[^1]: 1. Al0x\n    2. [\t] Qu9x", false, "Qu9x", "[^1]: 1. Al0x\n       1. \\[\t] Qu9x"],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} keeps tab box words where a move makes it a box: ${JSON.stringify(before)} in ${words}`, async () => {
    const edit = listTabEdit(before, before.indexOf(words) + 1, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = applyEdit(before, edit);
    expect(moved).toBe(after);
    const place: Place = words === "Qu9x" ? ["[\t] Qu9x", 5] : [words, 1];
    const editor = await editorTab(before, outdent, place);
    if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
    expect(tasks(moved)).toEqual(tasks(editor));
  });
}

for (const [before, outdent, after] of [
  ["- Al0x\n- Br1x\n  - [\t] Qu9x", false, "- Al0x\n  - Br1x\n    - \\[\t] Qu9x"],
  ["> - Al0x\n>   - Br1x\n>     - [\t] Qu9x", true, "> - Al0x\n> - Br1x\n>   - \\[\t] Qu9x"],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} over a selection keeps tab box words where a move makes it a box: ${JSON.stringify(before)}`, () => {
    const from = before.indexOf("Br1x") + 1;
    const edit = listSelectionTabEdit(before, from, before.indexOf("Qu9x") + 2, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(before, edit)).toBe(after);
  });
}

// A task's `[\t]` box that a move takes to a column where its tab is wider would read as words, so
// the key changes nothing there, on the marker line and below a bare marker alike.
for (const [before, outdent] of [
  ["- Al0x\n- [\t] Qu9x", false],
  ["- Al0x\n  - Br1x\n    - [\t] Qu9x", true],
  ["- Al0x\n-\n  [\t] Qu9x", false],
  ["> - Pa0x\n>   - Al0x\n>   -\n>     [\t] Qu9x", false],
  ["[^1]: - Al0x\n    -\n      [\t] Qu9x", false],
  ["- Pa0x\n  - Al0x\n    - Br1x\n    -\n      [\t] Qu9x", true],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} changes nothing where a task's tab box would stand at a column that makes it words: ${JSON.stringify(before)}`, () => {
    const edit = listTabEdit(before, before.indexOf("Qu9x") + 1, outdent);
    expect(edit === undefined ? undefined : applyEdit(before, edit)).toBe(before);
  });
}

// After the key, a caret on the task's marker line, in the indent before its box below, or in
// that box, stands where the editor's does, after the box, at the start of the task's words, so a
// word typed there stays the task's.
for (const [before, outdent, carets, after] of [
  ["- a\n-\n  [x] q", false, [4, 5, 8, 9, 10], "- a\n  - [x] q"],
  ["- a\n  - b\n  -\n    [x] q", true, [10, 13, 18, 20], "- a\n  - b\n-\n  [x] q"],
  ["- a\n  - x\n-\n  [x] q", false, [10], "- a\n  - x\n  -\n    [x] q"],
  ["> - a\n>   - b\n>   -\n>     [x] q", true, [14, 27], "> - a\n>   - b\n> -\n>   [x] q"],
] as const) {
  for (const caret of carets) {
    test(`${outdent ? "Shift+Tab" : "Tab"} leaves a caret before a task's box below its marker after the box: ${JSON.stringify(before)} at ${caret}`, () => {
      const edit = listTabEdit(before, caret, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      const placed = edit.map(caret);
      expect(placed).toBe(moved.indexOf("q"));
      expect(tasks(`${moved.slice(0, placed)}Z${moved.slice(placed)}`)).toEqual(
        tasks(moved.replace("] q", "] Zq"))
      );
    });
  }
}

// After the key, an end of a selection on the line of a task's box below its marker, in its
// indent, in the box or right after it, stands where the editor's caret does, past the box at the
// start of the task's words, as a caret there does, so a word typed over the selection keeps the
// task; with the task on its marker line, as before. Each selection runs from one of `froms` to
// one of `tos`; `typed` is the editor's text once `Z` is typed over the selection its own key
// leaves.
for (const [before, outdent, froms, tos, after, typed] of [
  ["- a\n-\n  [x] q", false, [6, 7, 8, 9, 10, 11], [13], "- a\n  - [x] q", "* a\n  * [x] Z"],
  [
    "- a\n  - b\n  -\n    [x] q",
    true,
    [14, 15, 16, 17, 18, 19, 20, 21],
    [23],
    "- a\n  - b\n-\n  [x] q",
    "* a\n  * b\n* [x] Z",
  ],
  [
    "> - a\n>   - b\n>   -\n>     [x] q",
    true,
    [20, 25, 26, 27],
    [31],
    "> - a\n>   - b\n> -\n>   [x] q",
    "> * a\n>   * b\n> * [x] Z",
  ],
  [
    "[^1]: - a\n    -\n      [x] q",
    false,
    [22, 23],
    [27],
    "[^1]: - a\n      - [x] q",
    "[^1]: * a\n      * [x] Z",
  ],
  ["- a\n-\n  [x]\n  q", false, [8, 9, 11], [15], "- a\n  - [x]\n    q", "* a\n  * [x] Z"],
  ["1. a\n2.\n   [ ] q", false, [8, 11, 12], [16], "1. a\n   1. [ ] q", "1. a\n   1. [ ] Z"],
  [
    "- a\n- b\n-\n  [x] q",
    false,
    [6],
    [10, 11, 12, 13, 14, 15],
    "- a\n  - b\n-\n  [x] q",
    "* a\n  * Zq",
  ],
  ["- a\n- [x] q", false, [4], [9], "- a\n  - [x] q", "* a\n  * [x] Zq"],
  ["- a\n  - b\n  - [x] q", true, [10], [17], "- a\n  - b\n- [x] q", "* a\n  * b\n* [x] Zq"],
  ["- a\n- b\n- [x] q", false, [6], [8, 10, 12, 14], "- a\n  - b\n- [x] q", "* a\n  * Zq"],
] as const) {
  for (const from of froms) {
    for (const to of tos) {
      test(`${outdent ? "Shift+Tab" : "Tab"} leaves an end of a selection before a task's box below its marker after the box: ${JSON.stringify(before)} from ${from} to ${to}`, () => {
        const edit = listSelectionTabEdit(before, from, to, outdent);
        if (edit === undefined) throw new Error("The key was not taken");
        const moved = applyEdit(before, edit);
        expect(moved).toBe(after);
        const over = `${moved.slice(0, edit.map(from))}Z${moved.slice(edit.map(to))}`;
        expect(tasks(over)).toEqual(tasks(typed));
      });
    }
  }
}
