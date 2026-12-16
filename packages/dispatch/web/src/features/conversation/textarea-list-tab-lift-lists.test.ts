/**
 * Shift+Tab's lift beside the lists after the old list: each stays a list of its own, as the
 * editor holds it, and the read-back refuses a plan that would join two lists.
 */

import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmFootnote } from "micromark-extension-gfm-footnote";

import { type MarkdownNode, paragraphWords } from "../../__tests__/markdown-list-items";
import { boxBlocks } from "./textarea-list-box-reading";
import { editedText } from "./textarea-list-edits";
import { applyEdit, editorTab } from "./textarea-list-fixture";
import { itemLiftPlan } from "./textarea-list-move";
import { readsBack } from "./textarea-list-readback";
import { listSelectionTabEdit, listTabEdit } from "./textarea-list-tab";
import { locate } from "./textarea-list-tree";

/** A node of the tree CommonMark with footnotes reads, with a list's kind and start. */
interface ListNode extends MarkdownNode {
  readonly ordered?: boolean | null;
  readonly start?: number | null;
  readonly children?: readonly ListNode[];
}

/** The blocks of `markdown` as CommonMark with footnotes reads them: each list as its kind,
 *  numbered from its start or of bullets, with its items' blocks; a quote or a footnote's
 *  definition as its blocks; a paragraph as its words. Two lists side by side read otherwise than
 *  one, and so does a numbered list that starts at another number. */
function lists(markdown: string): unknown[] {
  const show = (node: ListNode): unknown[] =>
    (node.children ?? []).map((block) => {
      if (block.type === "paragraph") return paragraphWords(block);
      if (block.type !== "list") return { [block.type]: show(block) };
      const items = (block.children ?? []).map(show);
      return { [block.ordered ? `numbered from ${block.start}` : "bullets"]: items };
    });
  return show(
    fromMarkdown(markdown, {
      extensions: [gfmFootnote()],
      mdastExtensions: [gfmFootnoteFromMarkdown()],
    })
  );
}

// Where the blocks after the list open with a list of the kind, bullet or delimiter of the list
// the lifted item then ends with, its own sublist or the one the items it takes in join, the lift
// writes that list with another bullet or delimiter, numbers kept, so it stays a list of its own,
// as the editor holds and writes it, at the top level, in a quote and in a footnote's definition.
// Where the delimiter it takes is the next list's own, as two delimiters leave only one, that list
// takes the other in turn, and so on. A bullet list takes the bullet the next list lacks, as three
// bullets always leave one, so the next list keeps its own. Another bullet or delimiter, or the
// other kind, already keeps a list apart.
for (const [before, after] of [
  ["- a\n  - b\n    * c\n  * d", "- a\n- b\n  * c\n  - d"],
  ["1. a\n   1. b\n      1) c\n   5) d", "1. a\n2. b\n   1) c\n   5. d"],
  ["- a\n  - b\n    1. c\n  2. d", "- a\n- b\n  1. c\n  2) d"],
  ["- a\n  - b\n    + x\n  - c\n  + d", "- a\n- b\n  + x\n  + c\n  - d"],
  ["1. a\n   1. b\n      1) x\n   2. c\n   7) d", "1. a\n2. b\n   1) x\n   2) c\n   7. d"],
  ["> - a\n>   - b\n>     * c\n>   * d", "> - a\n> - b\n>   * c\n>   - d"],
  ["[^1]: - a\n      - b\n        * c\n      * d", "[^1]: - a\n    - b\n      * c\n      - d"],
  ["- a\n  - b\n    * c\n  * d\n  * e", "- a\n- b\n  * c\n  - d\n  - e"],
  ["- a\n  - b\n    * c\n  * d\n  + e", "- a\n- b\n  * c\n  - d\n  + e"],
  ["- a\n  - b\n    * c\n  * d\n  - e\n  + f", "- a\n- b\n  * c\n  + d\n  - e\n  + f"],
  [
    "- a\n  - b\n    + x\n  - c\n  + d\n  * e\n  - f",
    "- a\n- b\n  + x\n  + c\n  - d\n  * e\n  - f",
  ],
  ["1. a\n   1. b\n      1) c\n   5) d\n   7. e", "1. a\n2. b\n   1) c\n   5. d\n   7) e"],
  [
    "1. a\n   1. b\n      1) c\n   5) d\n   7. e\n   9) f",
    "1. a\n2. b\n   1) c\n   5. d\n   7) e\n   9. f",
  ],
  ["- a\n  - b\n    1. c\n  2. d\n  3) e", "- a\n- b\n  1. c\n  2) d\n  3. e"],
  [
    "> 1. a\n>    1. b\n>       1) c\n>    5) d\n>    7. e",
    "> 1. a\n> 2. b\n>    1) c\n>    5. d\n>    7) e",
  ],
  [
    "[^1]: 1. a\n         1. b\n            1) c\n         5) d\n         7. e",
    "[^1]: 1. a\n    2. b\n       1) c\n         5. d\n         7) e",
  ],
  ["- a\n  - b\n    + c\n  * d", "- a\n- b\n  + c\n  * d"],
  ["- a\n  - b\n    1. c\n  * d", "- a\n- b\n  1. c\n  * d"],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps the lists after the old list apart from the lifted item's last list: ${JSON.stringify(before)}`, async () => {
      const at = before.indexOf("b");
      const edit =
        mode === "caret"
          ? listTabEdit(before, at + 1, true)
          : listSelectionTabEdit(before, at, at + 1, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = applyEdit(before, edit);
      expect(moved).toBe(after);
      const editor = await editorTab(before, true, ["b", 1]);
      if (editor === undefined || editor === "kept") throw new Error("The editor moved no item");
      expect(lists(moved)).toEqual(lists(editor));
    });
  }
}

// The read-back compares the list each item stands in: a plan that would join a list to the list
// before it in the same holder, though every item keeps its holder and its reading, is refused.
test("the read-back refuses a plan that joins two lists into one", () => {
  const text = "- a\n  - b\n    * c\n  * d";
  const b = text.indexOf("- b");
  const d = text.indexOf("* d");
  const edits = [
    { end: b, start: b - "  ".length, text: "" },
    { end: text.indexOf("* c"), start: text.indexOf("* c") - "  ".length, text: "" },
  ];
  const moved = [
    { at: b, marker: "-", to: { item: 0, kind: "beside" } },
    { at: d, to: { item: b, kind: "into" } },
  ] as const;
  expect(readsBack(text, edits, moved)).toBe(false);
  const apart = [...edits, { end: d + 1, start: d, text: "-" }];
  expect(readsBack(text, apart, moved)).toBe(true);
});

// An item the plan writes a marker for stands in the list that marker puts it in: Shift+Tab's own
// plan for `b`, which writes `+ c` to join `c` to `b`'s sublist `+ x` and `- d` to keep `d` apart,
// passes, and the same plan without those two marks, which writes `c` and `d` each as a list of
// its own, is refused.
test("the read-back refuses a plan whose marked item stands outside the list its marker names", () => {
  const text = "- a\n  - b\n    + x\n  - c\n  + d";
  const found = locate(boxBlocks(text), 2);
  if (found === undefined) throw new Error("No item stands on b's line");
  const plan = itemLiftPlan(text, found);
  if (plan === undefined || plan === "unchanged") throw new Error("Shift+Tab plans no lift");
  const edits = [...plan.edits].sort((a, b) => a.start - b.start);
  expect(editedText(text, edits)).toBe("- a\n- b\n  + x\n  + c\n  - d");
  expect(readsBack(text, edits, plan.moved)).toBe(true);
  const unmarked = edits.filter(
    (edit) => !(edit.end - edit.start === 1 && /^[-+*]$/.test(edit.text))
  );
  expect(editedText(text, unmarked)).toBe("- a\n- b\n  + x\n  - c\n  + d");
  expect(readsBack(text, unmarked, plan.moved)).toBe(false);
});
