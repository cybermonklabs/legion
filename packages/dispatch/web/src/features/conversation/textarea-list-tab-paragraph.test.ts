/**
 * Tab and Shift+Tab held to the Proof editor's own list Tab (`listTabTransaction`) on the same
 * document: with the caret, or a selection, on the first line of an item's later paragraph, which
 * is a list item line, and in the kind of list a moved item then stands in, which follows the
 * list it joins.
 */

import { expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { EditorState, listTabTransaction, TextSelection } from "@legion/proof-editor/testing";

import { gfmTree, paragraphWords, type TaskNode } from "../../__tests__/markdown-list-items";
import { applyEdit, pressNewline } from "./textarea-list-fixture";
import { listSelectionTabEdit } from "./textarea-list-tab";

/** A place in a text's words: `offset` characters into the first paragraph, in document order,
 *  whose words are `words`. */
type Place = readonly [words: string, offset: number];

/** A node of the tree GFM reads, with a list's kind and start. */
interface ListNode extends TaskNode {
  readonly ordered?: boolean | null;
  readonly start?: number | null;
  readonly children?: readonly ListNode[];
}

/** The blocks of `node` as GFM reads them (`gfmTree`): a list as its kind, numbered from its
 *  start or of bullets, with its items, each as its box and its blocks; a quote as its blocks; a
 *  paragraph as its words; any other block as its type. Two lists side by side read otherwise than
 *  one, and so does a numbered list that starts at another number. */
function outline(node: ListNode): unknown[] {
  return (node.children ?? []).map((block) => {
    if (block.type === "paragraph") return paragraphWords(block);
    if (block.type === "blockquote") return { quote: outline(block) };
    if (block.type !== "list") return block.type;
    const items = (block.children ?? []).map((item) => ({
      blocks: outline(item),
      box: item.checked ?? null,
    }));
    return { [block.ordered ? `numbered from ${block.start}` : "bullets"]: items };
  });
}

const engine = createHeadlessProof();

/** What the Proof editor's own Tab, or Shift+Tab where `outdent`, does (`listTabTransaction`) in
 *  the document it opens `markdown` as, with the selection from `from` to `to`: the Markdown it
 *  writes, `kept` where it takes the key and changes nothing, or undefined where it leaves the key
 *  to the browser. */
async function editorTab(
  markdown: string,
  outdent: boolean,
  from: Place,
  to: Place = from
): Promise<string | undefined> {
  const proof = await engine;
  const doc = proof.parseMarkdown(markdown);
  const position = ([words, offset]: Place) => {
    let at: number | undefined;
    doc.descendants((node, start) => {
      if (at !== undefined) return false;
      if (node.type.name === "paragraph" && node.textContent === words) at = start + 1 + offset;
      return true;
    });
    if (at === undefined) throw new Error(`No paragraph holds ${words}`);
    return at;
  };
  const selection = TextSelection.create(doc, position(from), position(to));
  const state = EditorState.create({ doc, schema: proof.schema, selection });
  const tab = listTabTransaction(state, outdent);
  if (tab === undefined) return undefined;
  return tab.docChanged ? proof.serializeMarkdown(tab.doc) : "kept";
}

/** The offset in `text` of `place`, where `words` first stand in it. */
function offsetOf(text: string, [words, offset]: Place): number {
  return text.indexOf(words) + offset;
}

/** Expects the key, Tab or Shift+Tab where `outdent`, with the selection from `from` to `to` in the
 *  box that holds `text`, to read as the Proof editor's own key in the same words reads, and
 *  returns the box's text after it with the key's edit. */
async function expectEditorReading(text: string, outdent: boolean, from: Place, to: Place = from) {
  const edit = listSelectionTabEdit(text, offsetOf(text, from), offsetOf(text, to), outdent);
  if (edit === undefined) throw new Error("The key was not taken");
  const editor = await editorTab(text, outdent, from, to);
  if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
  const moved = applyEdit(text, edit);
  expect(outline(gfmTree(moved))).toEqual(outline(gfmTree(editor)));
  return { edit, moved };
}

// The first line of a paragraph an item holds after its first block is a list item line, as the
// item's first paragraph's are, and the editor's caret there stands in that item: Tab moves the
// item, and Shift+Tab at the first level is taken and changes nothing, so the focus stays in the
// box. The caret stays in the word it stood in.
for (const [text, words] of [
  ["- Alpha\n- Bravo\n\n  Charlie", "Charlie"],
  ["- Alpha\n- Bravo\n  - Charlie\n\n  Delta", "Delta"],
  ["- Alpha\n- Bravo\n\n      code\n\n  Delta", "Delta"],
  ["- Alpha\n- Bravo\n  ```\n  x\n  ```\n  Delta", "Delta"],
  ["- Alpha\n- Bravo\n  # Head\n  Delta", "Delta"],
  ["- [ ] Alpha\n- [ ] Bravo\n\n  Delta", "Delta"],
  ["1. Alpha\n2. Bravo\n\n   Delta", "Delta"],
  ["> - Alpha\n> - Bravo\n>\n>   Charlie", "Charlie"],
] as const) {
  test(`Tab in the first line of an item's later paragraph moves the item as the editor does: ${JSON.stringify(text)}`, async () => {
    const { edit, moved } = await expectEditorReading(text, false, [words, 3]);
    const caret = edit.map(offsetOf(text, [words, 3]));
    expect(moved.slice(caret - 3, caret - 3 + words.length)).toBe(words);
  });

  test(`Shift+Tab in the first line of a first-level item's later paragraph is taken and keeps the text, as the editor does: ${JSON.stringify(text)}`, async () => {
    const caret = offsetOf(text, [words, 3]);
    const edit = listSelectionTabEdit(text, caret, caret, true);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(applyEdit(text, edit)).toBe(text);
    expect(edit.map(caret)).toBe(caret);
    expect(await editorTab(text, true, [words, 3])).toBe("kept");
  });
}

test("Shift+Tab in the first line of a sublist item's later paragraph lifts the item with it", async () => {
  const text = "- Alpha\n  - Bravo\n\n    Delta\n- Echo";
  const { edit, moved } = await expectEditorReading(text, true, ["Delta", 2]);
  expect(moved.slice(edit.map(offsetOf(text, ["Delta", 2])) - 2).startsWith("Delta")).toBe(true);
});

// The editor has no place in the indent before a later paragraph's first line, and reads a
// selection of that indent alone as a caret at the paragraph's start: Tab moves the item, and
// both ends then stand there.
test("Tab over the indent alone before an item's later paragraph moves the item", async () => {
  const text = "Alpha\n\n- Bravo\n- Charlie\n- Delta\n\n  Echo";
  const edit = listSelectionTabEdit(text, 34, 36, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = applyEdit(text, edit);
  const editor = await editorTab(text, false, ["Echo", 0]);
  if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
  expect(outline(gfmTree(moved))).toEqual(outline(gfmTree(editor)));
  expect([edit.map(34), edit.map(36)]).toEqual([moved.indexOf("Echo"), moved.indexOf("Echo")]);
});

// Shift+Tab puts the lifted item in its parent's list, as the editor's lift does: it takes that
// list's bullet, or its delimiter and the next number, so the parent's list stays one list, and
// the items the lifted item adopts keep their own list.
for (const [text, words] of [
  ["1. Step\n   - Detail\n2. Next", "Detail"],
  ["1. Step\n   - Detail\n   - More\n2. Next", "Detail"],
  ["- Alpha\n  1. Bravo\n- Charlie", "Bravo"],
  ["1. Alpha\n   1) Bravo\n2. Charlie", "Bravo"],
  ["- Alpha\n  + Bravo\n- Charlie", "Bravo"],
  ["* Alpha\n  - Bravo\n* Charlie", "Bravo"],
  ["1) Alpha\n   - Bravo\n2) Charlie", "Bravo"],
  ["> 1. Alpha\n>    - Bravo\n> 2. Charlie", "Bravo"],
  ["- [ ] Alpha\n  * [ ] Bravo\n- [ ] Charlie", "Bravo"],
] as const) {
  test(`Shift+Tab puts the lifted item in its parent's list as the editor does: ${JSON.stringify(text)}`, async () => {
    await expectEditorReading(text, true, [words, 2]);
  });
}

// Tab puts the item in the sublist the item before it ends with, as the editor's sink does: it
// takes that sublist's bullet, or its delimiter, so it joins that list rather than open another.
for (const [text, words] of [
  ["1. Alpha\n   1) Bravo\n2. Charlie", "Charlie"],
  ["- Alpha\n  + Bravo\n- Charlie", "Charlie"],
  ["1. Alpha\n   - Bravo\n2. Charlie", "Charlie"],
  ["- Alpha\n  1. Bravo\n- Charlie", "Charlie"],
  ["* Alpha\n  - Bravo\n* Charlie", "Charlie"],
  ["1) Alpha\n   1. Bravo\n2) Charlie", "Charlie"],
  ["> - Alpha\n>   + Bravo\n> - Charlie", "Charlie"],
  ["- [ ] Alpha\n  + [ ] Bravo\n- [ ] Charlie", "Charlie"],
] as const) {
  test(`Tab puts the item in the sublist before it as the editor does: ${JSON.stringify(text)}`, async () => {
    await expectEditorReading(text, false, [words, 2]);
  });
}

// Over a selection, each item the key moves takes the same marker as at a caret, and the items
// after the first follow it in the list it joins.
for (const [text, from, to, outdent] of [
  ["- Alpha\n  + Bravo\n- Charlie\n- Delta", "Charlie", "Delta", false],
  ["1. Alpha\n   1) Bravo\n2. Charlie\n3. Delta", "Charlie", "Delta", false],
  ["1. Step\n   - Detail\n   - More\n2. Next", "Detail", "More", true],
] as const) {
  test(`${outdent ? "Shift+Tab" : "Tab"} over a selection puts its items in the list as the editor does: ${JSON.stringify(text)}`, async () => {
    await expectEditorReading(text, outdent, [from, 1], [to, 2]);
  });
}

// A footnote's definition holds a list as a quote holds one, and Tab over the items of that list
// moves each that can move, as the editor's Tab does: the first stays, and the second goes in it.
test("Tab over the items of a list in a footnote's definition moves them as the editor does", async () => {
  const text = "[^1]: Note\n\n    - a\n    - b";
  const [from, to] = [offsetOf(text, ["a", 0]), offsetOf(text, ["b", 1])];
  const edit = listSelectionTabEdit(text, from, to, false);
  expect(edit === undefined ? undefined : applyEdit(text, edit)).toBe(
    "[^1]: Note\n\n    - a\n      - b"
  );
  expect(await editorTab(text, false, ["a", 0], ["b", 1])).toBe(
    "[^1]: Note\n\n    * a\n      * b\n"
  );
});

// The newline key on the empty last item of a sublist lifts it as Shift+Tab does, and the editor's
// Enter there lifts it as the editor's Shift+Tab does: into its parent's list, with that list's
// bullet, or its delimiter and the next number. The caret ends after the item's new marker.
for (const [text, marker] of [
  ["1. One\n   - x\n   - \n2. Two", "2. "],
  ["1) One\n   - x\n   - \n2) Two", "2) "],
  ["+ One\n  - x\n  - \n+ Two", "+ "],
] as const) {
  test(`the newline key lifts an empty last sublist item into its parent's list as the editor does: ${JSON.stringify(text)}`, async () => {
    const after = pressNewline(text, text.lastIndexOf("- \n") + 1);
    if (after === undefined) throw new Error("The key was not taken");
    const editor = await editorTab(text, true, ["", 0]);
    if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
    expect(outline(gfmTree(after.text))).toEqual(outline(gfmTree(editor)));
    expect(after.text.slice(0, after.caret).endsWith(`\n${marker}`)).toBe(true);
  });
}
