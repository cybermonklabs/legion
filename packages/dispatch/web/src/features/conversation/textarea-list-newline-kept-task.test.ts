import { expect, test } from "bun:test";
import {
  blockWords,
  firstItem,
  gfmItems,
  gfmTree,
  itemWords,
} from "../../__tests__/markdown-list-items";
import { pressedNewline, typeZed } from "./textarea-list-fixture";

// Enter before an empty task's later paragraph creates an unchecked task above it. The caret
// stays after the kept box, but moving up and typing into the new item must still make a task.
// Loading the empty box through Markdown loses the editor's task state, so these rows also hold
// the new item's visible checkbox after typing rather than comparing only stored empty markers.
for (const [family, before, at, parent, depth, checked] of [
  [
    "blank box after another task",
    "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n\n    more\n- [x] Bravo",
    25,
    "Zero",
    2,
    "[x]",
  ],
  ["checked box without padding", "- [x]\n\n  more", 5, null, 1, "[x]"],
  ["unchecked box without padding", "- [ ]\n\n  more", 0, null, 1, "[ ]"],
  [
    "nested checked box without padding",
    "- [ ] Zero\n  - [x]\n\n    more\n- [ ] Bravo",
    18,
    "Zero",
    2,
    "[x]",
  ],
  ["quoted checked box without padding", "> - [x]\n>\n>   more", 7, null, 1, "[x]"],
] as const) {
  test(`the newline key above a kept task box leaves an unchecked task to type into: ${family}`, () => {
    const result = pressedNewline(before, at);
    const keptLine = result.text.lastIndexOf("\n", result.caret - 1) + 1;
    const newItemEnd = keptLine - 1;
    const typed = typeZed(result.text, newItemEnd);
    const items = gfmItems(typed);

    expect(items.find(([words]) => words === "Zed")).toEqual(["Zed", parent, depth, false]);
    const kept = firstItem(gfmTree(typed), (item) => itemWords(item) === checked);
    expect(blockWords(kept)).toEqual([checked, "more"]);
    expect(result.text.slice(keptLine, result.caret)).toMatch(/- \[[ x]\][ \t]+$/);
    expect(result.text.slice(result.caret).replace(/^[\s>]+/, "")).toMatch(/^more/);
  });
}
