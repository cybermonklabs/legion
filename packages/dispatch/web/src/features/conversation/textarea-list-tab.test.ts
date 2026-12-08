import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { itemWords, type MarkdownNode } from "../../__tests__/markdown-list-items";
import {
  listNewlineEdit,
  listTabEdit,
  textareaListKey,
  textareaListNewline,
} from "./textarea-list-tab";

for (const [before, after, outdent] of [
  ["- Parent\n  - Child\n- Target", "- Parent\n  - Child\n  - Target", false],
  ["9. Parent\n   1. Child\n10. Target", "9. Parent\n   1. Child\n   10. Target", false],
  ["10. Parent\n    1. Child\n11. Target", "10. Parent\n    1. Child\n    11. Target", false],
  [" - Parent\n- Target", " - Parent\n   - Target", false],
  ["-  Parent\n- Target", "-  Parent\n   - Target", false],
  ["10.  Parent\n11. Target", "10.  Parent\n     1. Target", false],
  [
    "- [ ] Parent\n  - [x] Child\n- [ ] Target",
    "- [ ] Parent\n  - [x] Child\n  - [ ] Target",
    false,
  ],
  [
    "- Parent\n- Target\n  continuation\n\n  - Descendant\n- Tail",
    "- Parent\n  - Target\n    continuation\n\n    - Descendant\n- Tail",
    false,
  ],
  [
    "10. Parent\n    - Target\n      - Descendant\n11. Tail",
    "10. Parent\n- Target\n  - Descendant\n11. Tail",
    true,
  ],
  [
    "- Parent\n  - Before\n  - Target\n    more\n- Tail",
    "- Parent\n  - Before\n- Target\n  more\n- Tail",
    true,
  ],
] as const) {
  test(`moves only the item subtree: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, outdent);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    expect(before.slice(0, edit.start) + edit.replacement + before.slice(edit.end)).toBe(after);
    expect(edit.map(caret)).toBe(after.indexOf("Target") + 3);
  });
}

test("indent preserves the selected text through a following sibling", () => {
  const before = "- Before\n- Target\n- Tail";
  const edit = listTabEdit(before, 14, false);
  expect(edit).toBeDefined();
  if (edit === undefined) throw new Error("No list edit");
  const after = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
  const selection = [edit.map(14), edit.map(22)] as const;
  expect(after).toBe("- Before\n  - Target\n- Tail");
  expect(selection).toEqual([16, 24]);
  expect(after.slice(...selection)).toBe("get\n- Ta");
});

for (const continuation of ["continuation", " continuation"]) {
  test(`outdent keeps continuation text: ${JSON.stringify(continuation)}`, () => {
    const before = `- Parent\n  - Target\n${continuation}\n- Tail`;
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, true);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    const after = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
    const continuationStart = before.indexOf("continuation");
    const selection = [
      edit.map(continuationStart + 3),
      edit.map(before.indexOf("Tail") + 2),
    ] as const;
    expect(after).toBe("- Parent\n- Target\ncontinuation\n- Tail");
    expect(edit.map(caret)).toBe(14);
    expect(edit.map(continuationStart)).toBe(18);
    expect(selection).toEqual([21, 35]);
    expect(after.slice(...selection)).toBe("tinuation\n- Ta");
  });
}

for (const text of [
  "```md\n- Before\n- Target\n```",
  "    - Before\n    - Target",
  "Before\n\nTarget\n---",
  "Plain Target line",
]) {
  test(`keeps native Tab outside a list: ${JSON.stringify(text)}`, () => {
    expect(listTabEdit(text, text.indexOf("Target") + 3, false)).toBeUndefined();
  });
}

test("top-level outdent leaves the list marker intact", () => {
  expect(listTabEdit("- Before\n- Target", 14, true)?.replacement).toBe("");
});

for (const text of [
  "- Target\n- Next",
  "- Parent\n  - Target\n- Next",
  "- Before\n\nA paragraph\n\n- Target",
]) {
  test(`consumes Tab on a first sibling without an edit: ${JSON.stringify(text)}`, () => {
    const edit = listTabEdit(text, text.indexOf("Target") + 3, false);
    expect(edit?.replacement).toBe("");
    expect(edit?.map(3)).toBe(3);
  });
}

for (const state of ["readOnly", "disabled", "held", "composing", "keyCode229"] as const) {
  test(`leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(field.value.length, field.value.length);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      cancelable: true,
      isComposing: state === "composing",
      key: "Tab",
      keyCode: state === "keyCode229" ? 229 : 9,
    });
    expect(textareaListKey(event, field)).toBe(false);
    expect(event.defaultPrevented).toBe(false);
    expect(field.value).toBe("- Before\n- Target");
  });
}

/** How many list items CommonMark puts around the item whose own first line reads `text`, the item
 *  itself counted; 0 when no list item reads it, as when its line is another item's paragraph. */
function itemDepth(markdown: string, text: string): number {
  let found = 0;
  const walk = (node: MarkdownNode, depth: number) => {
    const inner = node.type === "listItem" ? depth + 1 : depth;
    if (node.type === "listItem" && found === 0 && itemWords(node) === text) found = inner;
    for (const child of node.children ?? []) walk(child, inner);
  };
  walk(
    fromMarkdown(markdown, {
      extensions: [gfmTaskListItem()],
      mdastExtensions: [gfmTaskListItemFromMarkdown()],
    }),
    0
  );
  return found;
}

function applyListKey(text: string, caret: number, outdent: boolean): string | undefined {
  const edit = listTabEdit(text, caret, outdent);
  if (edit === undefined) return undefined;
  return text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
}

// Tab nests the item one level, in the Markdown CommonMark reads. An ordered list interrupts a
// paragraph only when it starts at 1, so a numbered item indented under a sibling with no sublist
// yet must open a list that can, or its line becomes more of the sibling's paragraph and the item
// is gone. A list in a quote is a list too, and a tab after a marker reaches the next tab stop.
for (const before of [
  "1. Before\n2. Target\n3. After",
  "9. Before\n10. Target\n11. After",
  "1) Before\n2) Target",
  "1. Before\n\n   more\n2. Target",
  "> - Before\n> - Target",
  "-\tBefore\n-\tTarget",
]) {
  test(`Tab nests the item under its previous sibling: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, "Target")).toBe(1);
    const after = applyListKey(before, before.indexOf("Target") + 3, false);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", "Target")).toBe(2);
    expect(itemDepth(after ?? "", "Before")).toBe(1);
  });
}

// Tab indents a new empty item, Shift+Tab then outdents it rather than moving the focus, and
// the text typed next lands in the item at the level the keys left it.
for (const [parent, marker] of [
  ["- Parent", "- "],
  ["1. Parent", "2. "],
] as const) {
  test(`a new empty item takes Tab and then Shift+Tab: ${JSON.stringify(marker)}`, () => {
    const empty = `${parent}\n${marker}`;
    const indented = applyListKey(empty, empty.length, false);
    expect(indented).toBeDefined();
    if (indented === undefined) return;
    expect(itemDepth(`${indented}Typed`, "Typed")).toBe(2);
    const outdented = applyListKey(indented, indented.length, true);
    expect(outdented).toBeDefined();
    expect(itemDepth(`${outdented ?? ""}Typed`, "Typed")).toBe(1);
  });
}

// A bare marker, with no space after it, nested on the line after its parent's words is no list
// item to CommonMark: `-` underlines the parent's words as a heading, and `*` or `1.` is more of
// them. Shift+Tab still finds the item, so the focus stays in the box, and outdents it. An outdent
// keeps the item's number, as it does for a marker with a space, and `1.` after `1.` is the next
// item of the same list.
for (const [before, nested, outdented] of [
  ["- Parent\n-", "- Parent\n  -", "- Parent\n-"],
  ["* Parent\n*", "* Parent\n  *", "* Parent\n*"],
  ["1. Parent\n2.", "1. Parent\n   1.", "1. Parent\n1."],
] as const) {
  test(`Tab nests a bare marker and Shift+Tab outdents it: ${JSON.stringify(before)}`, () => {
    expect(applyListKey(before, before.length, false)).toBe(nested);
    const after = applyListKey(nested, nested.length, true);
    expect(after).toBe(outdented);
    expect(itemDepth(after ?? "", "Parent")).toBe(1);
    expect(itemDepth(after ?? "", "")).toBe(1);
  });
}

// Shift+Tab outdents its own item and changes no other item's level. The item's later
// siblings stay at their level as its children, as the Proof editor's lift leaves them: a
// document stores `2. Charlie\n   1. Delta` for the first row. Left as they were, `   3. Delta`
// becomes more of Charlie's paragraph, and `  2. Charlie` follows Bravo out to the first level.
for (const [before, word, later] of [
  ["1. Alpha\n   1. Bravo\n   2. Charlie\n   3. Delta", "Charlie", "Delta"],
  ["- Alpha\n  1. Bravo\n  2. Charlie", "Bravo", "Charlie"],
] as const) {
  test(`Shift+Tab keeps a later sibling's level: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, later)).toBe(2);
    const after = applyListKey(before, before.indexOf(word) + 3, true);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", word)).toBe(1);
    expect(itemDepth(after ?? "", later)).toBe(2);
  });
}

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  const edit = listNewlineEdit(text, caret);
  if (edit === undefined) return undefined;
  return text.slice(0, edit.start) + edit.text + text.slice(edit.end);
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay where they were, after the new item.
for (const [before, caret, after] of [
  ["- One", 5, "- One\n- "],
  ["* One", 5, "* One\n* "],
  ["+ One", 5, "+ One\n+ "],
  ["-   One", 7, "-   One\n-   "],
  ["1. One", 6, "1. One\n2. "],
  ["9. Nine", 7, "9. Nine\n10. "],
  ["1) One", 6, "1) One\n2) "],
  ["- [ ] One", 9, "- [ ] One\n- [ ] "],
  ["- [x] Done", 10, "- [x] Done\n- [ ] "],
  ["1. [X] Ship", 11, "1. [X] Ship\n2. [ ] "],
  ["- One\n  - Two", 13, "- One\n  - Two\n  - "],
  ["1. One\n   1. Two", 16, "1. One\n   1. Two\n   2. "],
  ["> - One", 7, "> - One\n> - "],
  ["- One\n- Two", 5, "- One\n- \n- Two"],
] as const) {
  test(`the newline key continues the list: ${JSON.stringify(before)} at ${caret}`, () => {
    const edit = listNewlineEdit(before, caret);
    if (edit === undefined) throw new Error("No list newline");
    expect(before.slice(0, edit.start) + edit.text + before.slice(edit.end)).toBe(after);
  });
}

// On an empty item the newline key ends the list: the item's marker goes, a task's box with it,
// and no line is added. A quote stays around the line. A new empty item that Tab nested under its
// parent's words is a list item too, though CommonMark reads it as more of those words.
for (const [before, after] of [
  ["- ", ""],
  ["1. ", ""],
  ["- [x] ", ""],
  ["- One\n- ", "- One\n"],
  ["1. One\n2. ", "1. One\n"],
  ["- [ ] One\n- [ ] ", "- [ ] One\n"],
  ["- One\n  - Two\n  - ", "- One\n  - Two\n"],
  ["> - One\n> - ", "> - One\n> "],
  ["- One\n  - ", "- One\n"],
  ["1. One\n   1. ", "1. One\n"],
  ["- One\n  -", "- One\n"],
  ["> - One\n>   - ", "> - One\n> "],
] as const) {
  test(`the newline key on an empty item ends the list: ${JSON.stringify(before)}`, () => {
    const ended = applyNewline(before);
    expect(ended).toBe(after);
    expect(ended?.split("\n").length).toBe(before.split("\n").length);
  });
}

// Away from the end of a list item's own line the newline key is the browser's: in plain text, in
// code, in an item's words, on an item's later line, on a number that cannot start a list inside
// a paragraph, and on a bare marker under a paragraph.
for (const [text, caret] of [
  ["Plain text", 10],
  ["# Heading", 9],
  ["- One", 3],
  ["```md\n- One", 11],
  ["    - One", 9],
  ["- One\n  more", 12],
  ["Before\n2. Two", 13],
  ["Before\n- ", 9],
] as const) {
  test(`the newline key stays native: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(listNewlineEdit(text, caret)).toBeUndefined();
  });
}

// CommonMark reads at most nine digits as a list number, so the item after 999999999 gets no
// marker: the newline key adds the browser's plain new line, and the list keeps its one item.
// The largest nine-digit number is still reached by counting on.
test("after item 999999999 the newline key adds a plain line and no marker", () => {
  const text = "999999999. One";
  expect(listNewlineEdit(text, text.length)).toBeUndefined();
  const native = `${text}\n`;
  const items: MarkdownNode[] = [];
  const walk = (node: MarkdownNode) => {
    if (node.type === "listItem") items.push(node);
    for (const child of node.children ?? []) walk(child);
  };
  walk(fromMarkdown(native));
  expect(items.map(itemWords)).toEqual(["One"]);
  expect(applyNewline("99999999. Eight")).toBe("99999999. Eight\n100000000. ");
});

// A list written with the newline key and Tab alone: the key continues each list, Tab nests the
// new item, the key continues the sublist, and the key on its empty item ends the list. CommonMark
// reads the second and third items under the first.
for (const [first, nested, next] of [
  ["- One", "- One\n  - Two\n  - Three", "  - "],
  ["1. One", "1. One\n   1. Two\n   2. Three", "   3. "],
  ["- [ ] One", "- [ ] One\n  - [ ] Two\n  - [ ] Three", "  - [ ] "],
] as const) {
  test(`the newline key and Tab write a nested list: ${JSON.stringify(first)}`, () => {
    let text = `${applyNewline(first)}Two`;
    text = applyListKey(text, text.length, false) ?? "";
    text = `${applyNewline(text)}Three`;
    expect(text).toBe(nested);
    expect(itemDepth(text, "One")).toBe(1);
    expect(itemDepth(text, "Two")).toBe(2);
    expect(itemDepth(text, "Three")).toBe(2);
    const continued = applyNewline(text);
    expect(continued).toBe(`${nested}\n${next}`);
    expect(applyNewline(continued ?? "")).toBe(`${nested}\n`);
  });
}

// The newline key leaves a box that takes no typing alone, as it does an input method's Enter,
// an Enter a host's own key took, and an Enter over a selection. Ctrl/Cmd+Enter and Alt+Enter
// stay the host's. Only the box's own newline key continues a list: Shift+Enter keeps its plain
// line where the newline key is Enter, and Enter keeps the host's send where Shift+Enter is.
for (const state of [
  "readOnly",
  "disabled",
  "held",
  "composing",
  "keyCode229",
  "prevented",
  "selection",
  "ctrlKey",
  "metaKey",
  "altKey",
  "Shift+Enter where Enter adds a line",
  "Enter where Enter sends",
] as const) {
  test(`the newline key leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(state === "selection" ? 11 : 17, 17);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      altKey: state === "altKey",
      cancelable: true,
      ctrlKey: state === "ctrlKey",
      isComposing: state === "composing",
      key: "Enter",
      keyCode: state === "keyCode229" ? 229 : 13,
      metaKey: state === "metaKey",
      shiftKey: state === "Shift+Enter where Enter adds a line",
    });
    if (state === "prevented") event.preventDefault();
    const newlineKey = state === "Enter where Enter sends" ? "Shift+Enter" : "Enter";
    expect(textareaListNewline(event, field, newlineKey)).toBe(false);
    expect(event.defaultPrevented).toBe(state === "prevented");
    expect(field.value).toBe("- Before\n- Target");
    expect([field.selectionStart, field.selectionEnd]).toEqual([
      state === "selection" ? 11 : 17,
      17,
    ]);
  });
}
