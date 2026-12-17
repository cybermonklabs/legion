/**
 * The textarea's list keys on the caret's line: the newline key continues and ends a list item
 * line, Tab and Shift-Tab change its indent by the lines above it, and every other line, and a
 * caret in a line's indent or markers, is left to the browser.
 *
 * A row's text marks the caret with `|`, or a selection with `{` and `}`.
 */

import { expect, test } from "bun:test";

import { listLineNewline, listLineTab } from "./list-line-keys";

function marked(text: string): { readonly text: string; readonly start: number; readonly end: number } {
  const caret = text.indexOf("|");
  if (caret >= 0) return { end: caret, start: caret, text: text.replace("|", "") };
  const start = text.indexOf("{");
  const end = text.indexOf("}") - 1;
  return { end, start, text: text.replace("{", "").replace("}", "") };
}

function mark(text: string, start: number, end: number): string {
  if (start === end) return `${text.slice(0, start)}|${text.slice(start)}`;
  return `${text.slice(0, start)}{${text.slice(start, end)}}${text.slice(end)}`;
}

/** The newline key's result in the row's notation, or `undefined` where the browser keeps it. */
function newline(before: string): string | undefined {
  const { text, start, end } = marked(before);
  const edit = listLineNewline(text, start, end);
  if (edit === undefined) return undefined;
  const after = text.slice(0, edit.start) + edit.text + text.slice(edit.end);
  return mark(after, edit.caret, edit.caret);
}

/** Tab's or Shift-Tab's result in the row's notation, or `undefined` where the browser keeps it. */
function tab(before: string, outdent: boolean): string | undefined {
  const { text, start, end } = marked(before);
  const edit = listLineTab(text, start, end, outdent);
  if (edit === undefined) return undefined;
  const after = text.slice(0, edit.start) + edit.text + text.slice(edit.end);
  return mark(after, edit.map(start), edit.map(end));
}

const CONTINUES: readonly (readonly [string, string])[] = [
  ["- One|", "- One\n- |"],
  ["* One|", "* One\n* |"],
  ["+ One|", "+ One\n+ |"],
  ["1. One|", "1. One\n2. |"],
  ["9) One|", "9) One\n10) |"],
  ["99. One|", "99. One\n100. |"],
  ["007. One|", "007. One\n008. |"],
  ["12345678. One|", "12345678. One\n12345679. |"],
  ["- [x] One|", "- [x] One\n- [ ] |"],
  ["- [X] One|", "- [X] One\n- [ ] |"],
  ["- [ ] One|", "- [ ] One\n- [ ] |"],
  ["1. [x] One|", "1. [x] One\n2. [ ] |"],
  ["  - One|", "  - One\n  - |"],
  ["> - One|", "> - One\n> - |"],
  ["> > 1. One|", "> > 1. One\n> > 2. |"],
  [">- One|", ">- One\n>- |"],
  ["\t- One|", "\t- One\n\t- |"],
  [" \t1) One|", " \t1) One\n \t2) |"],
  ["-\tOne|", "-\tOne\n-\t|"],
  ["-   One|", "-   One\n-   |"],
  ["- Al|pha", "- Al\n- |pha"],
  ["- |Alpha", "- \n- |Alpha"],
  ["- [x] |Alpha", "- [x] \n- [ ] |Alpha"],
  ["- Alpha |beta", "- Alpha \n- |beta"],
  ["x\n- One|\ny", "x\n- One\n- |\ny"],
  ["- - One|", "- - One\n  - |"],
  ["1. - One|", "1. - One\n   - |"],
  ["- 1. One|", "- 1. One\n  2. |"],
  ["- * * *|", "- * * *\n- |"],
  ["> 10. - [x] One|", "> 10. - [x] One\n>     - [ ] |"],
];

for (const [before, after] of CONTINUES) {
  test(`the newline key continues ${JSON.stringify(before)}`, () => {
    expect(newline(before)).toBe(after);
  });
}

const ENDS: readonly (readonly [string, string])[] = [
  ["- |", "|"],
  ["-|", "|"],
  ["  - |", "|"],
  ["1. |", "|"],
  ["10) |", "|"],
  ["- [ ] |", "|"],
  ["- [x]|", "|"],
  ["- - |", "|"],
  ["-   |", "|"],
  ["> - |", "> |"],
  ["> > 1. |", "> > |"],
  ["- One\n- |\nTwo", "- One\n|\nTwo"],
];

for (const [before, after] of ENDS) {
  test(`the newline key ends the list on ${JSON.stringify(before)}`, () => {
    expect(newline(before)).toBe(after);
  });
}

const LEFT_TO_THE_BROWSER: readonly string[] = [
  "One|",
  "|",
  "|- One",
  "-| One",
  "  |- One",
  "> |- One",
  "- [|x] One",
  "- [x]| One",
  "1|. One",
  "-One|",
  "1.One|",
  "1234567890. One|",
  "999999999. One|",
  "- - -|",
  "* * *|",
  "_ _ _|",
  "***|",
  "    code|",
  "{- One}",
  "- {One}",
];

for (const before of LEFT_TO_THE_BROWSER) {
  test(`the newline key is the browser's on ${JSON.stringify(before)}`, () => {
    expect(newline(before)).toBeUndefined();
  });
}

const TABS: readonly (readonly [string, string, boolean])[] = [
  ["- a\n- b|", "- a\n  - b|", false],
  ["- a\n  - b|", "- a\n- b|", true],
  ["1. a\n2. b|", "1. a\n   2. b|", false],
  ["1. a\n   2. b|", "1. a\n2. b|", true],
  ["10. a\n11. b|", "10. a\n    11. b|", false],
  ["- [ ] a\n- [x] b|", "- [ ] a\n  - [x] b|", false],
  ["-   a\n-   b|", "-   a\n    -   b|", false],
  ["-\ta\n- b|", "-\ta\n    - b|", false],
  ["-      code\n- b|", "-      code\n  - b|", false],
  ["-\n- b|", "-\n  - b|", false],
  ["- - a\n- b|", "- - a\n  - b|", false],
  ["- a\n  - x\n- b|", "- a\n  - x\n  - b|", false],
  ["  - a\n\n  - b|", "  - a\n\n    - b|", false],
  ["- a\npara\n- b|", "- a\npara\n  - b|", false],
  ["> - a\n> - b|", "> - a\n>   - b|", false],
  ["> - a\n> > c\n> - b|", "> - a\n> > c\n>   - b|", false],
  ["\t- a\n\t- b|", "\t- a\n\t  - b|", false],
  ["- a\n\t- b|", "- a\n- b|", true],
  ["- a\n  - b\n    - c|", "- a\n  - b\n  - c|", true],
  ["\t- a\n\t\t- b|", "\t- a\n\t- b|", true],
  ["  - a|", "- a|", true],
  ["> - a\n>   - b|", "> - a\n> - b|", true],
  ["- a\n- b|c", "- a\n  - b|c", false],
  ["- a\n|- b", "- a\n  |- b", false],
  ["- a\n  - b\n|  - c", "- a\n  - b\n|- c", true],
  ["- a\n{- b\n- c}", "- a\n  {- b\n  - c}", false],
  ["- a\n{- b\n}- c", "- a\n  {- b\n}- c", false],
  ["{- a\n- b}", "{- a\n  - b}", false],
  ["- a\n  {- b\n  - c}", "- a\n{- b\n- c}", true],
  ["- a\n{- b\ntext\n- c}", "- a\n  {- b\ntext\n  - c}", false],
  ["1. a\n- b|", "1. a\n   - b|", false],
];

for (const [before, after, outdent] of TABS) {
  test(`${outdent ? "Shift-Tab" : "Tab"} moves ${JSON.stringify(before)}`, () => {
    expect(tab(before, outdent)).toBe(after);
  });
}

// The first item of a list, and an item at the first level, stay as they are: the key is taken
// with no change, so the focus stays in the box.
const UNMOVED: readonly (readonly [string, boolean])[] = [
  ["- a|", false],
  ["- a\n  - b|", false],
  ["  - a\nlazy\n  - b|", false],
  ["- a\n> - b|", false],
  ["> - a\n\n> - b|", false],
  ["- a|", true],
  ["- a\n- b|", true],
  ["> - a|", true],
];

for (const [before, outdent] of UNMOVED) {
  test(`${outdent ? "Shift-Tab" : "Tab"} takes ${JSON.stringify(before)} and changes nothing`, () => {
    expect(tab(before, outdent)).toBe(before);
  });
}

const TAB_LEFT_TO_THE_BROWSER: readonly string[] = [
  "One|",
  "|",
  "- a\nOne|",
  "- a\n- - -|",
  "{One\nTwo}",
  "-One|",
];

for (const before of TAB_LEFT_TO_THE_BROWSER) {
  for (const outdent of [false, true]) {
    test(`${outdent ? "Shift-Tab" : "Tab"} is the browser's on ${JSON.stringify(before)}`, () => {
      expect(tab(before, outdent)).toBeUndefined();
    });
  }
}

// Each place of a caret on a list item line: in its indent, quote markers, list markers or task
// box the newline key is the browser's; from the start of the words on it continues the item.
test("the newline key acts from the start of the words, at each place of the line", () => {
  const text = "  > 1. [x] Alpha";
  const words = text.indexOf("Alpha");
  for (let caret = 0; caret <= text.length; caret++) {
    const edit = listLineNewline(text, caret, caret);
    if (caret < words) {
      expect({ caret, edit }).toEqual({ caret, edit: undefined });
    } else {
      expect({ caret, text: edit?.text }).toEqual({ caret, text: "\n  > 2. [ ] " });
    }
  }
});
