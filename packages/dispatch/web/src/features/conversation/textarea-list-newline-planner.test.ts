import { expect, spyOn, test } from "bun:test";
import * as markdown from "mdast-util-from-markdown";

import { applyNewlineEdit, pressedNewline } from "./textarea-list-fixture";
import { listNewlineEdit } from "./textarea-list-newline";
import { listTypingEdit } from "./textarea-list-typing";

// Where a split inside a code span would change its code, the caret takes the span's nearer edge,
// counted from where the caret stands, and the split goes there; the start where both are as near.
// A split changes the code where the span's code opens on the line after its fence and a task's
// new box comes before the new item's part, which then opens on a line of its own, as the lazy
// line under a quoted task does; where only blanks stand before the caret on a later line of the
// span, its containers aside, and a backtick after them, or before it opens the code; and where the
// caret's line ends inside the span. The end counts as an edge also where it stands on a later line
// than the caret. `|` marks the caret after the key.
for (const [before, carets, after] of [
  ["> - [ ] ```\n    * * ```\n> - a\n", [17, 18], "> - [ ] ```\n    * * ```\n> - [ ] |\n> - a\n"],
  [
    "- [x] ```\n      ```\n      fenced\n      ```",
    [10, 11, 12],
    "- [ ] \n- [x] |```\n      ```\n      fenced\n      ```",
  ],
  [
    "- [x] ```\n      ```\n      fenced\n      ```",
    [13, 14, 15],
    "- [x] ```\n      ```\n- [ ] |\n      fenced\n      ```",
  ],
  [
    "> - [x] ab\n>       ```\n>       fenced\n>       ```",
    [23],
    "> - [x] ab\n> - [ ] |```\n>       fenced\n>       ```",
  ],
  [
    "- [x] ab\n      ```\n      fenced\n      ```",
    [31],
    "- [x] ab\n      ```\n      fenced\n      ```\n- [ ] |",
  ],
  ["- abc `bcdefgh\n  i`", [14], "- abc `bcdefgh\n  i`\n- |"],
  ["- a `bc\n  defghij`", [7], "- a \n- |`bc\n  defghij`"],
  ["- a `bcd\n  `", [8], "- a \n- |`bcd\n  `"],
] as const) {
  for (const at of carets) {
    test(`the newline key in a code span it cannot split splits at its nearer edge: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressedNewline(before, at)).toEqual({
        caret: after.indexOf("|"),
        text: after.replace("|", ""),
      });
    });
  }
}

// An inline HTML tag that a split leaves alone on the split item's line stays as written, with no
// backslash: no spelling keeps it inline there, and a backslash would show the tag as words.
for (const [before, carets, after] of [
  ["- <b>tag</b> x", [4, 5], "- <b>\n- |tag</b> x"],
  ["1. <b>tag</b> x", [5], "1. <b>\n2. |tag</b> x"],
  ["> - <b>tag</b> x", [6], "> - <b>\n> - |tag</b> x"],
  ["- a\n  - <b>tag</b> x", [10], "- a\n  - <b>\n  - |tag</b> x"],
] as const) {
  for (const at of carets) {
    test(`the newline key leaves a tag alone on the split item's line as written: ${JSON.stringify(before)} at ${at}`, () => {
      expect(pressedNewline(before, at)).toEqual({
        caret: after.indexOf("|"),
        text: after.replace("|", ""),
      });
    });
  }
}

// A caret before or among the spaces of a hard break stands before the break, so the new item's
// words open with it; spaces cannot write a break at the start of a marker line's words, so the
// break goes there as a backslash. At the line's end the caret stands after the break, which the
// split item keeps. A task whose words open with such a break after its box, alone on its line,
// keeps the break, and the new task takes the words after it.
for (const [before, at, after] of [
  ["- Alpha beta  \n  next\n- Zed", 12, "- Alpha beta\n- |\\\n  next\n- Zed"],
  ["- Alpha beta  \n  next\n- Zed", 13, "- Alpha beta\n- |\\\n  next\n- Zed"],
  ["- Alpha beta  \n  next\n- Zed", 14, "- Alpha beta  \n  []()\n- |next\n- Zed"],
  [
    "1. \u2003lead\n\n   - [X]   \n         next",
    21,
    "1. \u2003lead\n\n   - [X]   \n     []()\n   - [ ] |next",
  ],
] as const) {
  test(`the newline key at a hard break of spaces splits on the break's side the editor's caret stands: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// The editor holds no place inside a link with no words, so where the new item's words open with
// one the caret ends before its `[`, past the delimiters of any mark around it, and words typed
// there stay outside it. A link with words keeps the caret past its `[`, where the editor types
// into the link, and a link earlier in the words moves no caret.
for (const [before, at, after] of [
  ["- []()b", 2, "- \n- |[]()b"],
  ["- a []()b", 4, "- a \n- |[]()b"],
  ["- **[]()b**", 2, "- \n- **|[]()b**"],
  ["- [x](u)b", 2, "- \n- [|x](u)b"],
  ["- a [x](u)b", 4, "- a \n- [|x](u)b"],
  ["- a []()b c", 8, "- a []()\n- |b c"],
] as const) {
  test(`the newline key leaves the caret where the editor's stands at a link opening the new item's words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// GFM reads `[\t]` as an unchecked task's box where the tab takes one column, so the new item
// after that task's words gets an empty box.
test("the newline key after a task whose box holds a tab gives the new item an empty box", () => {
  expect(pressedNewline("- [\t] a", 7)).toEqual({ caret: 14, text: "- [\t] a\n- [ ] " });
});

// A footnote's definition holds the list indented under it, so the newline key at the end of an
// item there continues that list inside the definition.
test("the newline key at the end of an item of a footnote's list continues that list", () => {
  expect(pressedNewline("[^1]: Note\n\n    - a\n    - b", 27)).toEqual({
    caret: 34,
    text: "[^1]: Note\n\n    - a\n    - b\n    - ",
  });
});

// On a definition's first line its label, colon and blank stand before the list as a quote's `>`
// does: a new line of the definition takes its later lines' four columns, never the label, which
// would start another definition, as the editor's Enter writes them.
for (const [before, at, after] of [
  ["[^1]: - a", 9, "[^1]: - a\n    - |"],
  ["[^1]: - a b", 9, "[^1]: - a\n    - | b"],
  ["[^1]: - a\n    - b", 9, "[^1]: - a\n    - |\n    - b"],
  ["[^1]: 1. a", 10, "[^1]: 1. a\n    2. |"],
  ["> [^1]: - a", 11, "> [^1]: - a\n>     - |"],
  ["[^1]: - a", 8, "[^1]: - \n    - |a"],
  ["x\n\n[^1]: - [ ] a", 15, "x\n\n[^1]: - [ ] \n    - [ ] |a"],
  ["[^1]: - \n    - b", 8, "[^1]: |\n\n    - b"],
  ["[^2]: 1.", 8, "[^2]: |"],
  ["[^2]: -", 7, "[^2]: |"],
  ["[^1]: - a\n    - ", 16, "[^1]: - a\n\n    |"],
] as const) {
  test(`the newline key in a list on a footnote's first line keeps the label: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// Where an item's marker or indent, or blanks, stand before the label, the key acts on the item of
// the definition's list, as the editor's Enter does, and a new line of the definition takes the
// four columns of its later lines past the item's content column: the blanks before the label are
// no column of the definition's later lines.
for (const [before, at, after] of [
  ["- [^1]: - a\n", 11, "- [^1]: - a\n      - |\n"],
  ["- [^1]: - a\n", 10, "- [^1]: - \n      - |a\n"],
  ["> - [^1]: - a\n", 13, "> - [^1]: - a\n>       - |\n"],
  ["- x\n- [^1]: - a\n", 15, "- x\n- [^1]: - a\n      - |\n"],
  ["- [^1]: - a\n        - b", 11, "- [^1]: - a\n      - |\n        - b"],
  ["   [^1]: - a b", 14, "   [^1]: - a b\n    - |"],
  ["   [^1]: - a b", 11, "   [^1]: - \n    - |a b"],
  ["  [^1]: - a b", 13, "  [^1]: - a b\n    - |"],
  [" [^1]: - a\n      - b c", 9, " [^1]: - \n    - |a\n      - b c"],
  ["[^1]: - a b\n\n   [^2]: - c d", 27, "[^1]: - a b\n\n   [^2]: - c d\n    - |"],
] as const) {
  test(`the newline key in a list on a footnote's first line after an item or blanks: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// A split at the start of an item on a definition's first line moves that item to the
// definition's four columns, and the item's later lines keep theirs, so a number that gains a
// digit moves them by that digit alone. GFM reads `[\t]` as a task's box only where its tab takes
// one column, and the key keeps the box's bytes: where the move makes words a task's box, a
// backslash before it keeps them words, as the editor escapes them; a `[\t]` task whose tab keeps
// its width at the new column stays a task.
for (const [before, at, after] of [
  ["[^1]: - [\t] a", 0, "[^1]: - \n    - |\\[\t] a"],
  ["[^1]: - [\t] a", 8, "[^1]: - \n    - |\\[\t] a"],
  ["[^1]: - [\t] a\n    - b", 0, "[^1]: - \n    - |\\[\t] a\n    - b"],
  ["[^1]: 9. a\n       - [\t] b", 0, "[^1]: 9. \n    10. |a\n        - \\[\t] b"],
  ["[^1]: 9. a\n       b", 0, "[^1]: 9. \n    10. |a\n        b"],
  ["[^1]:\t- [\t] a", 0, "[^1]:\t- [ ] \n    - [\t] |a"],
] as const) {
  test(`the newline key at the start of a definition's first-line item keeps its lines' reading: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// Where that move would make a `[\t]` task's box words, no form keeps the task with the box's
// bytes, which the key keeps, so the key changes nothing.
for (const [before, at] of [
  ["- P\n  [^1]: - [\t] a", 4],
  ["- P\n\n  [^1]: - [\t] a", 5],
  ["[^1]: 99. a\n        - [\t] b", 0],
  ["> [^1]: - [\t] a", 0],
] as const) {
  test(`the newline key changes nothing where a definition's first line would make a tab box's task words: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({ caret: at, text: before });
  });
}

// A caret before the label, in or right after the marker of the item that holds the definition,
// stands in that item, before its first block: the key changes nothing there, as a new empty item
// above would leave words typed at the caret before the label, which would make the definition
// words.
for (const [before, at] of [
  ["- [^1]: - a\n", 0],
  ["- [^1]: - a\n", 1],
  ["> - [^1]: - a\n", 2],
] as const) {
  test(`the newline key before a footnote's label on an item's marker line changes nothing: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({ caret: at, text: before });
  });
}

// A line of markers alone under an item's words inside a footnote's definition is the box's empty
// item there too, so the key splits or lifts as it does at the top level, and escapes no marker.
for (const [before, at, after] of [
  ["[^1]: - a\n      - ", 9, "[^1]: - a\n    - |\n      - "],
  ["[^1]: - a\n      - ", 8, "[^1]: - \n    - |a\n      - "],
  ["[^1]: - a\n      - ", 18, "[^1]: - a\n    - |"],
  ["[^1]: - a\n      - - ", 9, "[^1]: - a\n    - |\n      - - "],
  ["[^1]: - a\n      1. ", 9, "[^1]: - a\n    - |\n      1. "],
  ["[^1]: - a\n      - - ", 20, "[^1]: - a\n\n      -\n      - |"],
  ["> [^1]: - a\n>       - ", 11, "> [^1]: - a\n>     - |\n>       - "],
] as const) {
  test(`the newline key reads a line of markers under a footnote's item as its empty item: ${JSON.stringify(before)} at ${at}`, () => {
    expect(pressedNewline(before, at)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

// Words typed into the outer item of a two-marker line under an item's words: where that outer
// item is numbered other than 1, it cannot interrupt the words above once it holds words, so a
// blank line, inside any quote, goes before its line as well as after the typed words. Numbered
// 1, it interrupts them, and no blank line goes before it.
for (const [before, at, after] of [
  ["- Alpha\n  2. - ", 13, "- Alpha\n\n  2. Zed|\n\n     - "],
  ["- Alpha\n  10. - ", 14, "- Alpha\n\n  10. Zed|\n\n      - "],
  ["1. Alpha\n   2. - ", 15, "1. Alpha\n\n   2. Zed|\n\n      - "],
  ["1. Alpha\n   10. - ", 16, "1. Alpha\n\n   10. Zed|\n\n       - "],
  ["> - Alpha\n>   2. - ", 17, "> - Alpha\n>\n>   2. Zed|\n>\n>      - "],
  ["> - Alpha\n>   10. - ", 18, "> - Alpha\n>\n>   10. Zed|\n>\n>       - "],
  ["- Alpha\n  1. - ", 13, "- Alpha\n  1. Zed|\n\n     - "],
] as const) {
  test(`typing into the outer item of a two-marker line under words keeps it an item: ${JSON.stringify(before)} at ${at}`, () => {
    const typing = listTypingEdit(before, at, "Zed");
    expect(typing === undefined ? undefined : applyNewlineEdit(before, typing)).toEqual({
      caret: after.indexOf("|"),
      text: after.replace("|", ""),
    });
  });
}

/** Whether `probed`, a text the box's reading parsed, is `text` with lines put in that hold only
 *  quotes, blanks and maybe a `#`: a probe of `text`, which reads no other text. */
function probes(probed: string, text: string): boolean {
  const lines = text.split("\n");
  let next = 0;
  for (const line of probed.split("\n")) {
    if (next < lines.length && line === lines[next]) next++;
    else if (!/^[> \t]*#?$/.test(line)) return false;
  }
  return next === lines.length && probed !== text;
}

/** The texts the newline key reads whole with the caret at `caret`, in order: each parse of the
 *  box's reading, which takes the list's construct with the item columns it watches, but for a
 *  probe of the text read before it (`probes`). */
function textsRead(text: string, caret: number): string[] {
  const read = spyOn(markdown, "fromMarkdown");
  try {
    listNewlineEdit(text, caret);
    const texts: string[] = [];
    for (const [value, options] of read.mock.calls) {
      const watched = options?.extensions?.some(
        (extension) => "document" in extension && extension.document?.[45] !== undefined
      );
      const source = String(value);
      const last = texts.at(-1);
      if (watched && (last === undefined || !probes(source, last))) texts.push(source);
    }
    return texts;
  } finally {
    read.mockRestore();
  }
}

/** The distinct texts of more than one line that any parse of the newline key with the caret at
 *  `caret` reads, the box's and every other, but for a probe of one of them (`probes`). */
function distinctTextsRead(text: string, caret: number): string[] {
  const read = spyOn(markdown, "fromMarkdown");
  try {
    listNewlineEdit(text, caret);
    const sources = new Set(read.mock.calls.map(([value]) => String(value)));
    const whole = [...sources].filter((source) => source.includes("\n"));
    return whole.filter((source) => !whole.some((other) => probes(source, other)));
  } finally {
    read.mockRestore();
  }
}

// A key press reads at most nine texts: the text, and each form the contract judges with and
// without the word it types. The new marker's columns are read on its line alone.
test("the newline key reads at most nine texts where the plain form moves later lines", () => {
  expect(textsRead("- b\n      ===\n    1.", 3).length).toBeLessThanOrEqual(9);
});

// A lift reads whether Dispatch holds an item of the parent's list from the text it already read.
test("the newline key reads at most nine texts where it lifts an empty item after lines of markers", () => {
  const chain = "  - - \n    1. 1.\n  b\n";
  const text = `- a\n${chain.repeat(4)}- Last ${crypto.randomUUID()}`;
  expect(textsRead(text, 40).length).toBeLessThanOrEqual(9);
});

// Inside bold words whose line opens with block syntax, the line the split leaves is judged in the
// reading of the form the contract reads next, so the press reads no text cut at the split: every
// text it reads, the escape pass's readings with no item columns among them, ends as the text
// does, and they are nine at most.
test("the newline key reads no cut of the text inside bold words where it tries its forms", () => {
  const last = `       --- m ${crypto.randomUUID()}`;
  const text = `+ a\n  1. 1.\n  > q\n  * **d e**\n    <div>\n  1. a\n     # h\n    1. \`f g\`\n${last}`;
  const read = distinctTextsRead(text, 25);
  expect(read.filter((each) => !each.endsWith(last))).toEqual([]);
  expect(read.length).toBeLessThanOrEqual(9);
});
