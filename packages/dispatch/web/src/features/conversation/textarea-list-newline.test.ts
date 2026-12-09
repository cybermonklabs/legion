import { expect, test } from "bun:test";

import { gfmItems, markdownItems } from "../../__tests__/markdown-list-items";
import { listNewlineEdit, textareaListNewline } from "./textarea-list-tab";
import { applyListKey, itemDepth } from "./textarea-list-tab-fixture";

/** The text and caret after the newline key with the caret at `caret`, or undefined where the
 *  key is the browser's own newline. */
function pressNewline(text: string, caret = text.length) {
  const edit = listNewlineEdit(text, caret);
  if (edit === undefined) return undefined;
  return { caret: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
}

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  return pressNewline(text, caret)?.text;
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay after the new item, where they were unless the
// number grows wider or they are lazy (below).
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
    expect(applyNewline(before, caret)).toBe(after);
  });
}

// A number wider than the item's moves the new item's content column right by the width it gains,
// so the item's later lines at or past its content column move as far and stay in the new item,
// as they do when the editor's Enter splits the item there. A line the item reads lazily, less
// indented, and a blank line stay where they are. The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "9. Nine\n   1. Child",
    "9. Nine\n10. \n    1. Child",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["Child", "", 2, null],
    ],
  ],
  [
    "99. Nn\n    - Child",
    "99. Nn\n100. \n     - Child",
    12,
    [
      ["Nn", null, 1, null],
      ["", null, 1, null],
      ["Child", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   more words\n10. Ten",
    "9. Nine\n10. \n    more words\n10. Ten",
    12,
    [
      ["Nine", null, 1, null],
      ["more words", null, 1, null],
      ["Ten", null, 1, null],
    ],
  ],
  [
    "9. Nine\n   1. A\n\n   2. B",
    "9. Nine\n10. \n    1. A\n\n    2. B",
    12,
    [
      ["Nine", null, 1, null],
      ["", null, 1, null],
      ["A", "", 2, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "9. Nine\n   more\nlazy",
    "9. Nine\n10. \n    more\nlazy",
    12,
    [
      ["Nine", null, 1, null],
      ["more\nlazy", null, 1, null],
    ],
  ],
  [
    "9. \n   1. B",
    "9. \n10. \n    1. B",
    8,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key keeps a wider number's later lines in its item: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// The lines an item reads lazily right after its marker line, left of its content column or short
// of its quotes, would fall out of the list after the new item's marker line, which holds no
// words. So the newline key moves them to the item's content column, a wider number's shift
// included, inside the item's quotes. Once a line at the content column opens the new item's
// paragraph, the lazy lines after it continue that paragraph and stay. GFM reads the items the
// editor's Enter makes at the same place, though the editor writes the paragraph's line breaks
// as spaces. The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "- One\nlazy",
    "- One\n- \n  lazy",
    8,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "9. Nine\nlazy",
    "9. Nine\n10. \n    lazy",
    12,
    [
      ["Nine", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "- One\nlazy\nmore",
    "- One\n- \n  lazy\n  more",
    8,
    [
      ["One", null, 1, null],
      ["lazy\nmore", null, 1, null],
    ],
  ],
  [
    "- One\nlazy\n  more\nlast",
    "- One\n- \n  lazy\n  more\nlast",
    8,
    [
      ["One", null, 1, null],
      ["lazy\nmore\nlast", null, 1, null],
    ],
  ],
  [
    "> - One\n> lazy",
    "> - One\n> - \n>   lazy",
    12,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "> - One\nlazy",
    "> - One\n> - \n>   lazy",
    12,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    ">- One\nlazy",
    ">- One\n>- \n>   lazy",
    10,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
  [
    "> > - One\n> lazy",
    "> > - One\n> > - \n> >   lazy",
    16,
    [
      ["One", null, 1, null],
      ["lazy", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key's new item takes the item's lazy lines: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// A marker that ends its line before a blank line starts an empty item, which holds none of what
// follows. So where blank lines follow an item's marker line and the item goes on after them, in a
// later paragraph or a child list, the newline key puts the new item's marker line after the blank
// lines, right before that content, and the new item holds it, as it does after the editor's Enter
// at the same place. A wider number still moves the content right, and a task's new item still
// gets an empty box. An item that ends at the blank line, and one that goes on before it, get the
// new marker line right after their own line. The caret ends after the new item's marker.
for (const [before, after, caret, items] of [
  [
    "1. One\n\n   More of one\n2. Two",
    "1. One\n\n2. \n   More of one\n2. Two",
    11,
    [
      ["One", null, 1, null],
      ["More of one", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- One\n\n  - Kid\n- Two",
    "- One\n\n- \n  - Kid\n- Two",
    9,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "9. Nine\n\n   More\n10. Ten",
    "9. Nine\n\n10. \n    More\n10. Ten",
    13,
    [
      ["Nine", null, 1, null],
      ["More", null, 1, null],
      ["Ten", null, 1, null],
    ],
  ],
  [
    "> - One\n>\n>   More\n> - Two",
    "> - One\n>\n> - \n>   More\n> - Two",
    14,
    [
      ["One", null, 1, null],
      ["More", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- One\n\n\n  More\n- Two",
    "- One\n\n\n- \n  More\n- Two",
    10,
    [
      ["One", null, 1, null],
      ["More", null, 1, null],
      ["Two", null, 1, null],
    ],
  ],
  [
    "- [ ] One\n\n  More\n- [ ] Two",
    "- [ ] One\n\n- [ ] \n  More\n- [ ] Two",
    17,
    [
      ["One", null, 1, false],
      ["More", null, 1, false],
      ["Two", null, 1, false],
    ],
  ],
  [
    "- One\n\nAfter",
    "- One\n- \n\nAfter",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
    ],
  ],
  [
    "- One\n  - Kid\n\n  More\n- Two",
    "- One\n- \n  - Kid\n\n  More\n- Two",
    8,
    [
      ["One", null, 1, null],
      ["", null, 1, null],
      ["Kid", "", 2, null],
      ["Two", null, 1, null],
    ],
  ],
] as const) {
  test(`the newline key puts the new item's marker line after the blank lines its item goes on after: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
  });
}

// On an empty item, one that holds nothing beyond its marker line, the newline key ends the list:
// the item's marker goes, a task's box with it, and no line is added. A quote stays around the
// line. A new empty item that Tab nested under its parent's words is a list item too, though
// CommonMark reads it as more of those words.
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

// An item is empty only when it holds nothing beyond its marker line. On a blank marker line
// whose item holds more, nothing after the marker but maybe a task's box, the newline key splits
// the item as the editor's Enter does: the line keeps an empty item, and the new item of the same
// list takes the box, checked or not, and everything the item held. The caret ends at the end of
// the new item's marker line, after its box.
for (const [before, after, caret, items] of [
  [
    "- [ ]\n  words",
    "- \n- [ ]\n  words",
    8,
    [
      ["", null, 1, null],
      ["words", null, 1, false],
    ],
  ],
  [
    "- [x]\n  words",
    "- \n- [x]\n  words",
    8,
    [
      ["", null, 1, null],
      ["words", null, 1, true],
    ],
  ],
  [
    "- \n  - B",
    "- \n- \n  - B",
    5,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "-\n  - B",
    "-\n- \n  - B",
    4,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "1. \n   1. B",
    "1. \n2. \n   1. B",
    7,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
  [
    "> - \n>   - B",
    "> - \n> - \n>   - B",
    9,
    [
      ["", null, 1, null],
      ["", null, 1, null],
      ["B", "", 2, null],
    ],
  ],
] as const) {
  test(`the newline key on a blank marker line of an item that holds more splits it: ${JSON.stringify(before)}`, () => {
    expect(pressNewline(before, before.indexOf("\n"))).toEqual({ caret, text: after });
    expect(gfmItems(after)).toEqual(items);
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
  expect(markdownItems(native).map(([words]) => words)).toEqual(["One"]);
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

// The newline key makes its whole edit, the later lines it moves included, with one native
// insertText, so one undo takes it back, and then puts the caret at the end of the new item's
// marker line, which the edit reaches past.
test("the newline key's one insertText leaves the caret after the new item's marker", () => {
  const field = document.createElement("textarea");
  field.value = "9. Nine\n   1. Child";
  field.setSelectionRange(7, 7);
  const commands: (readonly [string, string])[] = [];
  const original = document.execCommand;
  // happy-dom has no execCommand. This one does what the browser's insertText does with the
  // text: it takes the selection's place, and the caret goes after it.
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string, _showUi: boolean, value: string) => {
      commands.push([command, value]);
      field.setRangeText(value, field.selectionStart, field.selectionEnd, "end");
      return true;
    },
  });
  try {
    const event = new KeyboardEvent("keydown", { cancelable: true, key: "Enter", keyCode: 13 });
    expect(textareaListNewline(event, field, "Enter")).toBe(true);
    expect(event.defaultPrevented).toBe(true);
    expect(commands).toEqual([["insertText", "\n10. \n    "]]);
    expect(field.value).toBe("9. Nine\n10. \n    1. Child");
    expect([field.selectionStart, field.selectionEnd]).toEqual([12, 12]);
  } finally {
    Object.defineProperty(document, "execCommand", { configurable: true, value: original });
  }
});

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
