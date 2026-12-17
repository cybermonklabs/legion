/** @stack real */
import { fromMarkdown } from "mdast-util-from-markdown";
import { blockValues, gfmItems, gfmTree, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { micromarkBlocks } from "../web/src/features/conversation/textarea-list-box-reading";
import { listNewlineEdit } from "../web/src/features/conversation/textarea-list-newline";
import { expect, test, type Locator } from "./test";
import { caret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const cases = [
  { label: "Tab after a marker before a tab and another marker", key: "Tab", before: "- z\n-\t- b", at: 5, item: 1, delta: 1 },
  { label: "Tab joins an empty marker with its first list item", key: "Tab", before: "- z\n-\n  1.\t-\tkid", at: 5, item: 1, delta: 1, last: "  - 1.    -   kid" },
  { label: "Shift+Tab over nested markers and tabs", key: "Shift+Tab", before: "- z\n  - a\n    -\t-\tb", words: "a", delta: -1 },
  { label: "Tab over nested list and quote markers", key: "Tab", before: "- z\n- a\n  > -\t> q", words: "a", delta: 1 },
  { label: "Tab over quote and list marker tabs", key: "Tab", before: "- z\n- a\n  - >\t-\tb", words: "a", delta: 1 },
  { label: "Tab over nested quote tabs", key: "Tab", before: "- z\n- a\n    >\t> q", words: "a", delta: 1 },
  { label: "Tab keeps a lazy literal quote tab", key: "Tab", before: "- z\n- a\n  > p\n        >\tq", words: "a", delta: 1, literal: ">\tq" },
  { label: "Shift+Tab keeps a lazy literal quote tab", key: "Shift+Tab", before: "- z\n  - a\n    > p\n          >\tq", words: "a", delta: -1, literal: ">\tq" },
  { label: "Tab expands the outer quote when an inner quote is lazy", key: "Tab", before: "- z\n- a\n   > > p\n   >\tq", words: "a", delta: 1, last: "     >    q" },
  { label: "Tab expands an empty quote tab", key: "Tab", before: "- old\n- move\n  >\t", at: 12, item: 1, delta: 1, last: "    > ", placed: 14 },
  { label: "Tab keeps a whole tab inside a quoted fence", key: "Tab", before: "- Parent\n- Item\n  > ```\n  > before\n  > \t\n  > after\n  > ```", words: "Item", delta: 1, block: "before\n\t\nafter", placed: 17 },
  { label: "Tab keeps a whole tab inside quoted HTML", key: "Tab", before: "- Parent\n- Item\n  > <pre>\n  > before\n  > \t\n  > after\n  > </pre>", words: "Item", delta: 1, block: "<pre>\nbefore\n\t\nafter\n</pre>", placed: 17 },
  { label: "Shift+Tab writes a quote-cut tab before HTML as spaces: pre", key: "Shift+Tab", before: "- z\n  - a\n    >\t<pre>\n    >\tx\n    >\t</pre>", words: "a", delta: -1, block: "  <pre>\n  x\n  </pre>", after: "- z\n- a\n  >   <pre>\n  >   x\n  >   </pre>" },
  { label: "Shift+Tab writes a quote-cut tab before HTML as spaces: div", key: "Shift+Tab", before: "- z\n  - a\n    >\t<div>\n    >\tx\n    >\t</div>", words: "a", delta: -1, block: "  <div>\n  x\n  </div>", after: "- z\n- a\n  >   <div>\n  >   x\n  >   </div>" },
  { label: "Shift+Tab writes a quote-cut tab before HTML as spaces: after a blank line", key: "Shift+Tab", before: "- z\n  - a\n\n    >\t<pre>\n    >\tx\n    >\t</pre>", words: "a", delta: -1, block: "  <pre>\n  x\n  </pre>", after: "- z\n- a\n\n  >   <pre>\n  >   x\n  >   </pre>" },
  { label: "Shift+Tab writes a quote-cut tab before HTML as spaces: after quoted words", key: "Shift+Tab", before: "- z\n  - a\n    >\tb\n    >\n    >\t<pre>\n    >\tx\n    >\t</pre>", words: "a", delta: -1, block: "  <pre>\n  x\n  </pre>", after: "- z\n- a\n  >   b\n  >\n  >   <pre>\n  >   x\n  >   </pre>" },
  { label: "Shift+Tab writes a quote-cut tab before HTML as spaces: after an empty quote line", key: "Shift+Tab", before: "- z\n  - a\n\n    >\t\n    >\t<pre>\n    >\tx\n    >\t</pre>", words: "a", delta: -1, block: "  <pre>\n  x\n  </pre>", after: "- z\n- a\n\n  >   \n  >   <pre>\n  >   x\n  >   </pre>" },
  { label: "Tab writes a whole quote tab before HTML as the quote's space", key: "Tab", before: "- z\n- a\n  >\t<pre>\n  >\tx\n  >\t</pre>", words: "a", delta: 1, block: "<pre>\nx\n</pre>", after: "- z\n  - a\n    > <pre>\n    > x\n    > </pre>" },
] as const;

for (const scenario of cases) {
  // SLOW(>=2s): Drives the real textarea, including focus, selection and native undo.
  test(`container boundary move: ${scenario.label}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(scenario.before);
    const at = "at" in scenario ? scenario.at : scenario.before.indexOf(scenario.words) + scenario.words.length;
    await caret(field, at);
    const original = gfmItems(scenario.before);
    const movedStart = "item" in scenario ? scenario.item : original.findIndex(([words]) => words === scenario.words);
    expect(movedStart).toBeGreaterThan(0);
    const firstMoved = scenario.before.indexOf("\n") + 1;
    await field.press(scenario.key);
    const after = await field.inputValue();
    expect(after).not.toBe(scenario.before);
    const expected = original.map(([words, parent, depth, checked], index) => {
      if (index === 0) return [words, parent, depth, checked];
      if (index === movedStart) return [words, scenario.delta > 0 ? original[0][0] : null, depth + scenario.delta, checked];
      return [words, parent, depth + scenario.delta, checked];
    });
    expect(gfmItems(after)).toEqual(expected);
    expect(after.slice(0, firstMoved)).toBe(scenario.before.slice(0, firstMoved));
    if ("literal" in scenario) expect(after).toContain(scenario.literal);
    if ("after" in scenario) expect(after).toBe(scenario.after);
    if ("last" in scenario) expect(after.split("\n").at(-1)).toBe(scenario.last);
    if ("block" in scenario) {
      expect(blockValues(scenario.before)).toEqual([scenario.block]);
      expect(blockValues(after)).toEqual([scenario.block]);
    }
    await expect(field).toBeFocused();
    const selection = await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd]);
    expect(selection[0]).toBe(selection[1]);
    if ("words" in scenario) expect(after.slice(selection[0] - scenario.words.length, selection[0])).toBe(scenario.words);
    if ("placed" in scenario) expect(selection).toEqual([scenario.placed, scenario.placed]);
    console.log("CONTAINER_BOUNDARY " + JSON.stringify({ label: scenario.label, before: scenario.before, after, selection, items: gfmItems(after) }));
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(scenario.before);
  });
}

test("newline preserves a lazy literal quote tab", async ({ page }) => {
  const before = "9. a\n   > p\n         >\tq";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, 4);
  await field.press("Enter");
  const after = await field.inputValue();
  expect(after).not.toBe(before);
  expect(after).toContain(">\tq");
  expect(gfmItems(after)).toEqual([["a", null, 1, null], ["", null, 1, null]]);
  await expect(field).toBeFocused();
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

test("newline keeps words under an empty tab-padded sublist marker", async ({ page }) => {
  const before = "-  Zed\n\n      2.\t\n         kid";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.indexOf("Zed") + 3);
  expect(gfmItems(before)).toEqual([["Zed", null, 1, null], ["kid", "Zed", 2, null]]);
  await field.press("Enter");
  const after = await field.inputValue();
  expect(gfmItems(after)).toEqual([["Zed", null, 1, null], ["", null, 1, null], ["kid", "", 2, null]]);
  await expect(field).toBeFocused();
  console.log("EMPTY_SUBLIST_MARKER " + JSON.stringify({ before, after }));
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

for (const [kind, before] of [
  ["fence", "- z\n-\n  ```\n  x\n  ```"],
  ["quote", "- z\n-\n  > q"],
  ["indented code", "- z\n-\n      code"],
  ["heading", "- z\n-\n  # h"],
  ["HTML", "- z\n-\n  <div>\n  x\n  </div>"],
  ["table", "- z\n-\n  | a |\n  | - |\n  | b |"],
  ["thematic break", "- z\n-\n  ***"],
  ["ordered list from 2", "- z\n-\n  2. kid"],
] as const) {
  // SLOW(>=2s): Drives the real textarea and its native undo history.
  test(`container boundary moves an empty item before its first ${kind} without adding a blank`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, 5);
    await field.press("Tab");
    const block = before.slice(before.indexOf("\n", 4) + 1);
    const after = "- z\n  - \n" + block.split("\n").map((line) => "  " + line).join("\n");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([8, 8]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [label, before, after, placed] of [
  ["empty adopted item", "- z\n  - a\n  -", "- z\n- a\n  -", 7],
  ["empty adopted item before a quote", "- z\n  - a\n  -\n    > q", "- z\n- a\n  -\n    > q", 7],
  ["ordered inner list from two", "- z\n  - a\n  - 2. x", "- z\n  - a\n  - 2. x", 9],
  ["shared parent marker", "- z\n  - - a\n  - b", "- z\n  -\n  - a\n  - b", 13],
  ["shared marker after a continuation", "- y\n  z\n  - - a", "- y\n  z\n  -\n  - a", 17],
  ["unmoved sibling tab", "- z\n  - a\n  -\tb\n    -\tc", "- z\n- a\n  -\tb\n    -\tc", 7],
  ["unmoved quoted sibling tab", "> - z\n>   - a\n>   -\tb", "> - z\n> - a\n>   -\tb", 11],
] as const) {
  // SLOW(>=2s): Drives Shift-Tab in the real textarea, including native undo and refusals.
  test(`container lift without added blanks: ${label}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("a") + 1);
    await field.press("Shift+Tab");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    if (after !== before) {
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(before);
    }
  });
}

for (const [id, before, at, after, placed] of [
  ["P-code", "-    ab\n\n    code", 6, "-    a\n-    b\n\n    code", 12],
  ["P-sibling", "-  ab\n  - kid", 4, "-  a\n-  b\n  - kid", 8],
  ["P-lazy-dash", "-    ab\n    - kid", 6, "-    a\n-    b\n    - kid", 12],
  ["P-lazy-quote", "-    ab\n    > kid", 6, "-    a\n-    b\n    > kid", 12],
  ["P-digit", "9.   ab\n\n    code", 6, "9.   a\n10.  b\n\n    code", 12],
  ["P-quoted", "> -    ab\n>\n>     code", 8, "> -    a\n> -    b\n>\n>     code", 16],
  ["P-tab", "-\t ab\n\n    code", 4, "-\t a\n-    b\n\n    code", 10],
] as const) {
  // SLOW(>=2s): Splits the real textarea and checks its native undo step.
  test(`newline retains split content column: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [id, before, at, after, placed] of [
  ["T-new-task-tab", "- [ ]\tb", 7, "- [ ]\tb\n- [ ] ", 14],
  ["T-new-task-tab-checked", "- [x]\tb\n- c", 7, "- [x]\tb\n- [ ] \n- c", 14],
  ["T-new-task-tab-code", "- [ ]\tb\n\n\t  code", 7, "- [ ]\tb\n\n- [ ] \n\n\t  code", 15],
  ["T-task-start", "- [x]\ta", 6, "- [ ] \n- [x]\ta", 13],
  ["T-task-start-spaces", "- [ ]   a b", 8, "- [ ] \n- [ ]   a b", 13],
  ["T-task-start-numbered", "1. [x]\ta", 7, "1. [ ] \n2. [x]\ta", 15],
  ["T-task-start-quote", "> - [x]\ta", 8, "> - [ ] \n> - [x]\ta", 17],
] as const) {
  // SLOW(>=2s): Splits the real textarea and checks its native undo step.
  test(`newline writes a new empty task as its box and one space: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): Lifts an empty task in the real textarea and checks its native undo step.
test("newline lifts an empty last task and keeps its separator: T-lift-tab", async ({ page }) => {
  const before = "- a\n  - [x] b\n  - [x]\t";
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.length);
  await field.press("Enter");
  await expect(field).toHaveValue("- a\n  - [x] b\n- [ ]\t");
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([20, 20]);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

for (const [id, before, at] of [
  ["J-begin-in-item", "- a\n\n      code\n  1) b", 21],
  ["J-begin-top", "    code\n1) b", 12],
  ["K-code-bullet", "- a\n\n      code\n  - b", 20],
  ["K-code-top-blank", "    code\n\n1) b", 13],
  ["K-code-quote", "> - a\n>\n>       code\n>   - b", 27],
  ["K-bullet-top-blank", "    code\n\n- b", 12],
  ["K-code-bullet-blank", "- a\n\n      code\n\n  - b", 21],
  ["K-code-deeper", "- x\n  - a\n\n        code\n    - b", 30],
  ["Q-code-same-line", "    code\n- > - b", 15],
  ["Q-code-same-line-nested", "    code\n- > > - b", 17],
  ["Q-code-top-same-line", "    code\n> - b", 13],
] as const) {
  // SLOW(>=2s): Keeps the real textarea unchanged where its empty item would read as words.
  test(`newline refuses an unreadable empty item after indented code: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(before);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([at, at]);
  });
}

for (const [id, before, at, after, placed, items, codePath] of [
  ["J-begin-control", "- a\n\n      code\n  1) b c", 23, "- a\n\n      code\n  1) b \n  2) c", 29, [["a", null, 1], ["b", "a", 2], ["c", "a", 2]], [0, 0, 1]],
  ["K-fence-bullet", "- a\n\n  ```\n  code\n  ```\n  - b", 28, "- a\n\n  ```\n  code\n  ```\n  - \n  - b", 33, [["a", null, 1], ["", "a", 2], ["b", "a", 2]], [0, 0, 1]],
  ["E-list-end", "    code\n1) a", 13, "    code\n1) a\n2) ", 17, [["a", null, 1], ["", null, 1]], [0]],
  ["E-list-start", "    code\n1) a\n2) b", 17, "    code\n1) a\n2) \n3) b", 21, [["a", null, 1], ["", null, 1], ["b", null, 1]], [0]],
  ["E-quote-earlier", "    code\n>\n> - b", 15, "    code\n>\n> - \n> - b", 20, [["", null, 1], ["b", null, 1]], [0]],
  ["Q-code-earlier-line", "    code\n- >\n  > - b", 19, "    code\n- >\n  > - \n  > - b", 26, [["", null, 1], ["", "", 2], ["b", "", 2]], [0]],
  ["E-heading-quote", "    code\n> # x\n> - b", 19, "    code\n> # x\n> - \n> - b", 24, [["", null, 1], ["b", null, 1]], [0]],
  ["E-code-after-empty-list", "1.\n\n    code\n2. b", 16, "1.\n\n    code\n2. \n3. b", 20, [["", null, 1], ["", null, 1], ["b", null, 1]], [1]],
  ["E-code-after-heading-quote", "> # x\n    code\n- b", 17, "> # x\n    code\n- \n- b", 20, [["", null, 1], ["b", null, 1]], [1]],
  ["T-empty-task-after-code", "- a\n\n      code\n  - [x] b", 24, "- a\n\n      code\n  - [ ] \n  - [x] b", 33, [["a", null, 1], ["[ ]", "a", 2], ["b", "a", 2]], [0, 0, 1]],
  ["E-code-after-list", "-    a\n\n    code\n\n1) b", 21, "-    a\n\n    code\n\n1) \n2) b", 25, [["a", null, 1], ["", null, 1], ["b", null, 1]], [1]],
  ["E-heading-quote-code", "> # x\n    code\n\n1) b", 19, "> # x\n    code\n\n1) \n2) b", 23, [["", null, 1], ["b", null, 1]], [1]],
] as const) {
  // SLOW(>=2s): Splits the real textarea and preserves its intended items, code holder and undo.
  test(`newline preserves a readable empty item after code: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    const actual = await field.inputValue();
    expect(gfmItems(actual).map(([words, parent, depth]) => [words, parent, depth])).toEqual(items);
    const code = codePath.reduce<MarkdownNode | undefined>((node, index) => node?.children?.[index], gfmTree(actual));
    expect(code).toMatchObject({ type: "code", value: "code" });
    expect(blockValues(actual)).toEqual(blockValues(before));
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [id, before, at, items] of [
  ["P-para-quote", "para\n- > - b", 11, [["", 1], ["", 2], ["b", 2]]],
  ["P-para-quote-nested", "para\n- > > - b", 13, [["", 1], ["", 2], ["b", 2]]],
  ["P-para-top-quote", "para\n> - b", 9, [["", 1], ["b", 1]]],
  ["P-para-in-item", "- x\n\n  para\n  - > - b", 20, [["x", 1], ["", 2], ["", 3], ["b", 3]]],
] as const) {
  // SLOW(>=2s): Checks the real textarea's reader-compatible split after a paragraph and its undo.
  test(`newline preserves a same-line quoted empty item after a paragraph: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    const actual = await field.inputValue();
    const placed = actual.lastIndexOf("b");
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    expect(gfmItems(actual).map(([words, , depth]) => [words, depth])).toEqual(items);
    expect(actual).toContain("para");
    expect(actual.slice(placed)).toBe("b");
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

test("newline preserves a same-line quoted empty item after a paragraph: P-para-earlier-line", async ({ page }) => {
  // SLOW(>=2s): Keeps the exact earlier-line quote move after a paragraph and its native undo.
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "para\n- >\n  > - b";
  await field.fill(before);
  await caret(field, 15);
  await field.press("Enter");
  await expect(field).toHaveValue("para\n- >\n  > - \n  > - b");
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([22, 22]);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

for (const [id, before, at, items] of [
  ["D-def-item", "[r]: /u\n- b", 10, [["", 1], ["b", 1]]],
  ["D-def-quote", "[r]: /u\n- > - b", 14, [["", 1], ["", 2], ["b", 2]]],
  ["D-def-top-quote", "[r]: /u\n> - b", 12, [["", 1], ["b", 1]]],
  ["D-def-in-quote", "> [r]: /u\n> - b", 14, [["", 1], ["b", 1]]],
  ["D-def-in-item", "- [r]: /u\n  - b", 14, [["", 1], ["", 2], ["b", 2]]],
  ["Q-nospace-start", ">- > - b", 7, [["", 1], ["", 2], ["b", 2]]],
  ["Q-nospace-end", ">- > - b", 8, [["", 1], ["b", 2], ["", 2]]],
  ["Q-nospace-num", ">1. > 1. b", 9, [["", 1], ["", 2], ["b", 2]]],
  ["Q-nospace-in-item", "- >- > - b", 9, [["", 1], ["", 2], ["", 3], ["b", 3]]],
  ["Q-nospace-tab", ">-\t> - b", 7, [["", 1], ["", 2], ["b", 2]]],
] as const) {
  // SLOW(>=2s): Checks the reader's item holders in the real textarea and its native undo.
  test(`newline keeps empty items and quote holders: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    const actual = await field.inputValue();
    expect(gfmItems(actual).map(([words, , depth]) => [words, depth])).toEqual(items);
    const placed = id === "Q-nospace-end" ? actual.length : actual.lastIndexOf("b");
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    if (id.startsWith("D-def-")) expect(actual).toContain("[r]: /u");
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [id, before, at, after, placed] of [
  ["D-def-blank", "[r]: /u\n\n- b", 11, "[r]: /u\n\n- \n- b", 14],
  ["Q-space-start", "> - > - b", 8, "> - > - \n>   > - b", 17],
] as const) {
  // SLOW(>=2s): Keeps the adjacent readable shapes' exact move and native undo.
  test(`newline keeps already readable empty markers: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

test("Tab refuses an unreadable empty item after indented code: K-tab-code", async ({ page }) => {
  // SLOW(>=2s): Checks R2's unchanged value, focus and caret in the real textarea.
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- a\n\n      code\n- ";
  await field.fill(before);
  await caret(field, 18);
  await field.press("Tab");
  await expect(field).toHaveValue(before);
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([18, 18]);
});

test("Tab preserves a readable empty item after fenced code: K-tab-fence", async ({ page }) => {
  // SLOW(>=2s): Moves the real item and checks its reader's holder, code and native undo.
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- a\n\n  ```\n  code\n  ```\n- ";
  await field.fill(before);
  await caret(field, 26);
  await field.press("Tab");
  const after = "- a\n\n  ```\n  code\n  ```\n  - ";
  await expect(field).toHaveValue(after);
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([28, 28]);
  expect(gfmItems(await field.inputValue()).map(([words, parent, depth]) => [words, parent, depth])).toEqual([["a", null, 1], ["", "a", 2]]);
  expect(blockValues(await field.inputValue())).toEqual(["code"]);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

for (const [id, before, at] of [
  ["X-heading", "- a\n\n  ===", 3],
  ["X-code", "- a\n\n      code", 3],
  ["Y-heading", "-    a\n    ===", 6],
  ["Y-code", "-    a\n\n          code", 6],
  ["B-blank-split-code", "- a b\n\n      code", 3],
  ["E-end-code-moves", "-    a\n    b\n\n    code", 12],
  ["P-lift-para", "- P\n  - B\n  -\npara", 13],
] as const) {
  // SLOW(>=2s): Presses the newline key in the real textarea, where words typed after a move would change a later block.
  test(`newline refuses where typed words would change a later block: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(before);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([at, at]);
  });
}

for (const [id, before, at, after, placed] of [
  ["Y-code2", "-    a\n    b\n\n          code", 6, "-    a\n- \n  b\n\n       code", 9],
  ["Y-underline", "-    a\n    -", 6, "-    a\n- \n  \\-", 9],
  ["Y-ordered2", "-    a\n    2. kid", 6, "-    a\n- \n  2\\. kid", 9],
  ["Q-quote-control", "- a\n  > b", 3, "- a\n- \n  > b", 6],
  ["Q-quote-blank-control", "- a\n\n  > b", 3, "- a\n\n- \n  > b", 7],
] as const) {
  // SLOW(>=2s): Splits the real textarea and checks its native undo step.
  test(`newline moves where typed words keep every later block: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

/** Each list item's paragraphs, by their words, in document order. */
function itemParagraphs(markdown: string): string[][] {
  const items: string[][] = [];
  const visit = (node: MarkdownNode) => {
    if (node.type === "listItem") {
      items.push(
        (node.children ?? [])
          .filter((child) => child.type === "paragraph")
          .map((paragraph) => (paragraph.children ?? []).map((child) => child.value ?? "").join(""))
      );
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(fromMarkdown(markdown) as MarkdownNode);
  return items;
}

for (const [id, before, at, after, placed, typed, paragraphs] of [
  ["X-para-control", "- a\n\n  b", 3, "- a\n\n- \n  b", 7, "- a\n\n- Zed\n  b", [["a"], ["Zed\nb"]]],
  ["B-blank-split-more", "- a b\n\n  more", 3, "- a\n-  b\n\n   more", 6, "- a\n- Zed b\n\n   more", [["a"], ["Zed b", "more"]]],
] as const) {
  // SLOW(>=2s): Splits the real textarea, then types at the caret it leaves.
  test(`newline moves and typed words join only the new item's own paragraph: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
    // Native Undo restores the text, not a portable caret, before this second keypress.
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await page.keyboard.type("Zed");
    await expect(field).toHaveValue(typed);
    expect(itemParagraphs(await field.inputValue())).toEqual(paragraphs);
  });
}

function codeKinds(markdown: string) {
  let inline = 0;
  let block = 0;
  const visit = (node: MarkdownNode) => {
    if (node.type === "inlineCode") inline++;
    if (node.type === "code") block++;
    for (const child of node.children ?? []) visit(child);
  };
  visit(fromMarkdown(markdown));
  return { inline, block };
}

for (const [id, before, at] of [
  ["I-code-blank", "- a ```x\n   y``` z", 11],
  ["I-code-blank-indent", "- a ```x\n   y``` z", 9],
  ["I-code-blank-tab", "- a ```x\n  \ty``` z", 11],
  ["I-code-blank-quote", "> - a ```x\n>    y``` z", 15],
] as const) {
  // SLOW(>=2s): Splits inline code in the real textarea, then undoes the edit.
  test(`newline keeps inline code: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    expect(codeKinds(before)).toEqual({ inline: 1, block: 0 });
    await field.press("Enter");
    const after = await field.inputValue();
    expect(codeKinds(after)).toEqual({ inline: 2, block: 0 });
    const items = gfmItems(after);
    expect(items).toHaveLength(2);
    expect(items[0][0]).toMatch(/^a(?:\s|$)/);
    expect(items[1][0]).toMatch(/(?:\s|^)z$/);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [id, before, at, after, placed] of [
  ["W-lazy-sibling", "-  a\n  b\n  - kid", 4, "-  a\n  b\n  - kid", 4],
  ["W-lazy-sibling-3", "-  a\n   b\n  - kid", 4, "-  a\n   b\n  - kid", 4],
  ["W-lazy-code", "-    a\n    b\n\n    code", 6, "-    a\n    b\n\n    code", 6],
  ["W-lazy-moves", "-    a\n    b", 6, "-    a\n- \n  b", 9],
  ["W-one-space-child-moves", "- a\n  b\n  - kid", 3, "- a\n- \n  b\n  - kid", 6],
  ["V-link-soft", "-  [a\n  ](https://x.y)\n  - kid", 5, "-  [a\n  ](https://x.y)\n  - kid", 5],
  ["V-link-backslash", "-  [a\\\n  ](https://x.y)\n  - kid", 6, "-  [a\\\n  ](https://x.y)\n  - kid", 6],
  ["V-link-spaces", "-  [a  \n  ](https://x.y)\n  - kid", 7, "-  [a  \n  ](https://x.y)\n  - kid", 7],
  ["V-bullet-after-child", "-  a\n   - inner\n  - kid", 4, "-  a\n   - inner\n  - kid", 4],
  ["V-inside-child-moves", "-  a\n   - inner", 4, "-  a\n- \n  - inner", 7],
  ["V-bullet", "-  a\n  - kid", 4, "-  a\n  - kid", 4],
  ["V-ord3", "1.  a\n   - kid", 5, "1.  a\n   - kid", 5],
  ["V-ord3-sibling", "1.  a\n   2. kid", 5, "1.  a\n   2. kid", 5],
  ["V-ord2-moves", "1.  a\n  - kid", 5, "1.  a\n2. \n  - kid", 9],
  ["V-child-moves", "- a\n  - kid", 3, "- a\n- \n  - kid", 6],
  ["V-no-later", "-  a", 4, "-  a\n- ", 7],
] as const) {
  // SLOW(>=2s): Checks outside-block refusals and inside-block moves in the real textarea.
  test(`newline refuses only outside capture: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    if (before !== after) {
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(before);
    }
  });
}

function htmlOwners(text: string) {
  const found: { depth: number; words: string; value: string }[] = [];
  const visit = (node: MarkdownNode, depth: number, words: string) => {
    if (node.type === "listItem") {
      depth += 1;
      const paragraph = node.children?.find((child) => child.type === "paragraph");
      words = (paragraph?.children ?? []).map((child) => child.value ?? "").join("");
    }
    if (node.type === "html") found.push({ depth, words, value: node.value ?? "" });
    for (const child of node.children ?? []) visit(child, depth, words);
  };
  visit(fromMarkdown(text), 0, "");
  return found;
}

for (const [key, before, after, placed, depth] of [
  ["Shift+Tab", "- z\n- a\n\n  -\t\n    <pre>\n    code\n    </pre>", "- z\n- a\n\n- \n  <pre>\n  code\n  </pre>", 11, 1],
  ["Tab", "- z\n- a\n\n-\t\n  <pre>\n  code\n  </pre>", "- z\n- a\n\n  - \n    <pre>\n    code\n    </pre>", 13, 2],
] as const) {
  // SLOW(>=2s): Checks that a moved empty marker cannot eject its HTML when words follow.
  test(`empty marker padding keeps typed HTML: ${key}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    const at = before.indexOf("\t");
    await caret(field, at);
    await field.press(key);
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    expect(htmlOwners(await field.inputValue())).toEqual([{ depth, words: "", value: "<pre>\ncode\n</pre>" }]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
    await caret(field, at);
    await field.press(key);
    await field.pressSequentially("Zed");
    expect(htmlOwners(await field.inputValue())).toEqual([{ depth, words: "Zed", value: "<pre>\ncode\n</pre>" }]);
  });
}

for (const [label, key, before, at, after, placed] of [
  ["moved bullet", "Tab", "- z\n-\t", 6, "- z\n  - ", 8],
  ["moved numbered", "Tab", "1. z\n2.\t", 8, "1. z\n   1. ", 11],
  ["moved nested descendants", "Tab", "- z\n- a\n  -\t\n    1.\t", 7, "- z\n  - a\n    - \n      1. ", 9],
  ["unchanged adopted descendants", "Shift+Tab", "- z\n- a\n  - b\n  -\t\n    -\t\n      1.\t", 12, "- z\n- a\n- b\n  -\t\n    -\t\n      1.\t", 10],
] as const) {
  // SLOW(>=2s): Native undo of the moved subtree needs a real textarea.
  test(`empty marker padding: ${label}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await field.press(key);
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed, placed]);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): An unmoved tab ending at the content column keeps its bytes and its child.
test("empty marker padding keeps an unmoved equal-column tab", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "  -\t\n    - kid";
  await field.fill(before);
  await caret(field, 4);
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(before);
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([4, 4]);
  await field.pressSequentially("Zed");
  await expect(field).toHaveValue("  -\tZed\n    - kid");
  expect(gfmItems(await field.inputValue())).toEqual([["Zed", null, 1, null], ["kid", "Zed", 2, null]]);
});

for (const [id, before, at, after, placed, words] of [
  ["H-chain-end", "- Alpha\n  - \n    - Bravo\n      - Charlie", 40, "- Alpha\n  - \n    - Bravo\n      - Charlie\n      - ", 49, ["Charlie", ""]],
  ["H-chain-end-num", "- Alpha\n  - \n    1. Bravo\n       1. Charlie", 43, "- Alpha\n  - \n    1. Bravo\n       1. Charlie\n       2. ", 54, ["Charlie", ""]],
  ["H-chain-end-quote", "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie", 48, "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie\n>       - ", 59, ["Charlie", ""]],
  ["H-chain-end-blank", "- Alpha\n  - \n    - Bravo\n\n      - Charlie", 41, "- Alpha\n  - \n    - Bravo\n\n      - Charlie\n      - ", 50, ["Charlie", ""]],
  ["H-chain-start", "- Alpha\n  - \n    - Bravo\n      - Charlie", 33, "- Alpha\n  - \n    - Bravo\n\n      - \n      - Charlie", 43, ["", "Charlie"]],
] as const) {
  // SLOW(>=2s): The comment textarea's selection and native undo require the real stack.
  test(`newline preserves a chain-held raw sublist: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await expect(field).toHaveValue(before);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([at, at]);
    expect(gfmItems(before).filter(([, parent]) => parent === "Bravo").map(([word]) => word)).toEqual(["Charlie"]);
    await field.press("Enter");
    const actual = await field.inputValue();
    expect(actual).toBe(after);
    await expect(field).toBeFocused();
    const selection = await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd]);
    expect(selection).toEqual([placed, placed]);
    const items = gfmItems(actual);
    expect(items.filter(([, parent]) => parent === "Bravo").map(([word]) => word)).toEqual(words);
    console.log("H_CHAIN_NEWLINE " + JSON.stringify({ id, before, actual, selection, items }));
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [id, before, at, after, placed] of [
  ["H-lift-bullet-marker", "- Alpha\n  - \n    - Bravo\n      - Charlie", 10, "- Alpha\n\n  - \n  - \n    - Bravo\n      - Charlie", 18],
  ["H-lift-bullet-end", "- Alpha\n  - \n    - Bravo\n      - Charlie", 12, "- Alpha\n\n  - \n  - \n    - Bravo\n      - Charlie", 18],
  ["H-lift-num-marker", "- Alpha\n  - \n    1. Bravo\n       1. Charlie", 10, "- Alpha\n\n  - \n  - \n    1. Bravo\n       1. Charlie", 18],
  ["H-lift-num-end", "- Alpha\n  - \n    1. Bravo\n       1. Charlie", 12, "- Alpha\n\n  - \n  - \n    1. Bravo\n       1. Charlie", 18],
  ["H-lift-quote-marker", "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie", 14, "> - Alpha\n>\n>   - \n>   - \n>     - Bravo\n>       - Charlie", 25],
  ["H-lift-quote-end", "> - Alpha\n>   - \n>     - Bravo\n>       - Charlie", 16, "> - Alpha\n>\n>   - \n>   - \n>     - Bravo\n>       - Charlie", 25],
  ["H-lift-blank-marker", "- Alpha\n  - \n    - Bravo\n\n      - Charlie", 10, "- Alpha\n\n  - \n  - \n    - Bravo\n\n      - Charlie", 18],
  ["H-lift-blank-end", "- Alpha\n  - \n    - Bravo\n\n      - Charlie", 12, "- Alpha\n\n  - \n  - \n    - Bravo\n\n      - Charlie", 18],
] as const) {
  // SLOW(>=2s): Only the real textarea owns the trusted key, returned caret and native undo steps.
  // Intent table v44, O4's rows: the empty chain-held ancestor splits as O3 says, a new empty item
  // right before it, and it keeps its descendants.
  test(`newline splits a chain-held empty ancestor before its descendants: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, at);
    await expect(field).toHaveValue(before);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([at, at]);
    const keydown = await field.evaluateHandle((element: HTMLTextAreaElement) => {
      const observation = { trusted: false };
      element.addEventListener("keydown", (event) => {
        observation.trusted = event.key === "Enter" && event.isTrusted;
      }, { capture: true, once: true });
      return observation;
    });
    await field.press("Enter");
    const reading = await field.evaluate((element: HTMLTextAreaElement) => ({
      actual: element.value,
      selection: [element.selectionStart, element.selectionEnd],
      focused: element.ownerDocument.activeElement === element,
    }));
    expect(reading.actual).toBe(after);
    expect(reading.selection).toEqual([placed, placed]);
    expect(reading.focused).toBe(true);
    expect(await keydown.evaluate((observation) => observation.trusted)).toBe(true);
    await keydown.dispose();
    const items = gfmItems(reading.actual);
    expect(items).toEqual([
      ["Alpha", null, 1, null],
      ["", "Alpha", 2, null],
      ["", "Alpha", 2, null],
      ["Bravo", "", 3, null],
      ["Charlie", "Bravo", 4, null],
    ]);
    await page.keyboard.type("Zed");
    const typed = await field.inputValue();
    expect(typed).toBe(after.slice(0, placed) + "Zed" + after.slice(placed));
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([placed + 3, placed + 3]);
    const typedItems = gfmItems(typed).map(([words, , depth]) => [words, depth]);
    expect(typedItems).toEqual([
      ["Alpha", 1],
      ["", 2],
      ["Zed", 2],
      ["Bravo", 3],
      ["Charlie", 4],
    ]);
    console.log("H_CHAIN_SPLIT " + JSON.stringify({ id, before, at, ...reading, items, typed, typedItems }));
    // React's write of the controlled box's defaultValue ends each run of typing, so every typed
    // character is a native undo step of its own, before the Enter's one step.
    for (const left of ["Ze", "Z", ""]) {
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(after.slice(0, placed) + left + after.slice(placed));
    }
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
    await expect(field).toBeFocused();
  });
}

/** Each list item as its first paragraph's words, soft line breaks kept, and its depth, in
 *  document order: the reading `zz-compare/preflight.ts` checks a contract's `typedItems` with. */
function rawItemDepths(text: string): [string, number][] {
  const items: [string, number][] = [];
  const visit = (node: MarkdownNode, depth: number) => {
    const inner = node.type === "listItem" ? depth + 1 : depth;
    if (node.type === "listItem") {
      const first = node.children?.[0];
      items.push([first?.type === "paragraph" ? rawWords(first) : "", inner]);
    }
    for (const child of node.children ?? []) visit(child, inner);
  };
  visit(gfmTree(text), 0);
  return items;
}

function rawWords(node: MarkdownNode): string {
  return node.value ?? (node.children ?? []).map(rawWords).join("");
}

function rawHeadings(text: string): string[] {
  const headings: string[] = [];
  const visit = (node: MarkdownNode) => {
    if (node.type === "heading") headings.push(rawWords(node));
    for (const child of node.children ?? []) visit(child);
  };
  visit(gfmTree(text));
  return headings;
}

type ItemDepths = readonly (readonly [string, number])[];

type RawBlock =
  | readonly ["paragraph" | "code" | "html", string]
  | readonly ["heading", number, string]
  | readonly ["list", boolean, number | null, readonly RawBlock[]]
  | readonly ["item", boolean | null, readonly RawBlock[]]
  | readonly ["quote", readonly RawBlock[]];

const paragraph = (words: string): RawBlock => ["paragraph", words];
const item = (...blocks: RawBlock[]): RawBlock => ["item", null, blocks];
const bullets = (...items: RawBlock[]): RawBlock => ["list", false, null, items];
const numbers = (start: number, ...items: RawBlock[]): RawBlock => ["list", true, start, items];
const quoted = (...blocks: RawBlock[]): RawBlock => ["quote", blocks];

function rawBlocks(text: string): readonly RawBlock[] {
  const visit = (node: MarkdownNode & { ordered?: boolean; start?: number | null; checked?: boolean | null; depth?: number }): RawBlock => {
    switch (node.type) {
      case "paragraph":
      case "code":
      case "html":
        return [node.type, rawWords(node)];
      case "heading":
        if (node.depth === undefined) throw new Error("A raw heading has no level");
        return ["heading", node.depth, rawWords(node)];
      case "list":
        if (node.ordered === undefined) throw new Error("A raw list has no kind");
        return ["list", node.ordered, node.start ?? null, (node.children ?? []).map(visit)];
      case "listItem":
        return ["item", node.checked ?? null, (node.children ?? []).map(visit)];
      case "blockquote":
        return ["quote", (node.children ?? []).map(visit)];
      default:
        throw new Error(`Unmapped raw block: ${node.type}`);
    }
  };
  return (gfmTree(text).children ?? []).map(visit);
}

function rawParagraphInlines(text: string): readonly (readonly unknown[])[] {
  const paragraphs: unknown[][] = [];
  // Source positions move with the split; inline kinds, attributes and children must not disappear.
  const inline = (node: MarkdownNode): unknown => Object.fromEntries(
    Object.entries(node)
      .filter(([key]) => key !== "position")
      .map(([key, value]) => [key, key === "children" ? (value as readonly MarkdownNode[]).map(inline) : value])
  );
  const visit = (node: MarkdownNode) => {
    if (node.type === "paragraph") paragraphs.push((node.children ?? []).map(inline));
    for (const child of node.children ?? []) visit(child);
  };
  visit(gfmTree(text));
  return paragraphs;
}

type RawReading = (
  | { readonly items: ItemDepths; readonly blocks?: readonly RawBlock[] }
  | { readonly items?: ItemDepths; readonly blocks: readonly RawBlock[] }
) & {
  readonly inlines?: readonly (readonly unknown[])[];
};

type RawContextRow = RawReading & {
  readonly id: string;
  readonly before: string;
  readonly at: number;
  readonly after: string;
  readonly placed: number;
  readonly headings?: readonly string[];
  readonly unchangedSuffix?: string;
  readonly typed: (RawReading & { readonly keys: readonly string[]; readonly at: number; readonly headings?: readonly string[] }) | null;
};

/** Difference-(2) ancestors can already read as headings before the key; only a row with an
 *  authorized paragraph repair supplies a different expected heading reading. */
async function newlineInRawContext(field: Locator, row: RawContextRow) {
  const { id, before, at, after, placed, items, typed, unchangedSuffix } = row;
  const selection = () => field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd]);
  await field.fill(before);
  await caret(field, at);
  await expect(field).toHaveValue(before);
  await expect(field).toBeFocused();
  expect(await selection()).toEqual([at, at]);
  if (unchangedSuffix !== undefined) expect(before.slice(-unchangedSuffix.length)).toBe(unchangedSuffix);
  const keydown = await field.evaluateHandle((element: HTMLTextAreaElement) => {
    const observation = { trusted: false };
    element.addEventListener("keydown", (event) => {
      observation.trusted = event.key === "Enter" && event.isTrusted;
    }, { capture: true, once: true });
    return observation;
  });
  await field.press("Enter");
  const reading = await field.evaluate((element: HTMLTextAreaElement) => ({
    actual: element.value,
    selection: [element.selectionStart, element.selectionEnd],
    focused: element.ownerDocument.activeElement === element,
  }));
  const read = rawItemDepths(reading.actual);
  const inlines = row.inlines === undefined ? undefined : rawParagraphInlines(reading.actual);
  console.log("RAW_CONTEXT_NEWLINE " + JSON.stringify({ id, before, at, ...reading, items: read, inlines }));
  expect(reading.actual).toBe(after);
  if (unchangedSuffix !== undefined) expect(reading.actual.slice(-unchangedSuffix.length)).toBe(unchangedSuffix);
  expect(reading.selection).toEqual([placed, placed]);
  expect(reading.focused).toBe(true);
  expect(await keydown.evaluate((observation) => observation.trusted)).toBe(true);
  await keydown.dispose();
  if (items !== undefined) expect(read).toEqual(items);
  if (row.blocks !== undefined) expect(rawBlocks(reading.actual)).toEqual(row.blocks);
  if (row.inlines !== undefined) expect(inlines).toEqual(row.inlines);
  expect(rawHeadings(reading.actual)).toEqual(row.headings ?? rawHeadings(before));
  if (typed !== null) {
    for (const key of typed.keys) await field.press(key);
    expect(await selection()).toEqual([typed.at, typed.at]);
    await field.page().keyboard.type("Zed");
    const text = await field.inputValue();
    const typedItems = rawItemDepths(text);
    const typedInlines = typed.inlines === undefined ? undefined : rawParagraphInlines(text);
    console.log("RAW_CONTEXT_TYPED " + JSON.stringify({ id, keys: typed.keys, at: typed.at, typed: text, typedItems, inlines: typedInlines }));
    expect(text).toBe(after.slice(0, typed.at) + "Zed" + after.slice(typed.at));
    if (unchangedSuffix !== undefined) expect(text.slice(-unchangedSuffix.length)).toBe(unchangedSuffix);
    await expect(field).toBeFocused();
    expect(await selection()).toEqual([typed.at + 3, typed.at + 3]);
    if (typed.items !== undefined) expect(typedItems).toEqual(typed.items);
    if (typed.blocks !== undefined) expect(rawBlocks(text)).toEqual(typed.blocks);
    if (typed.inlines !== undefined) expect(typedInlines).toEqual(typed.inlines);
    expect(rawHeadings(text)).toEqual(typed.headings ?? row.headings ?? rawHeadings(before));
    // React's write of the controlled box's defaultValue ends each run of typing, so every typed
    // character is a native undo step of its own, before the Enter's one step.
    for (const left of ["Ze", "Z", ""]) {
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(after.slice(0, typed.at) + left + after.slice(typed.at));
    }
  }
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
  await expect(field).toBeFocused();
}

interface RawExpectation {
  readonly headings?: readonly string[];
  readonly blocks?: readonly RawBlock[];
  readonly typedBlocks?: readonly RawBlock[];
}

const rawContextRows: readonly (readonly [string, string, number, string, number, ItemDepths, ItemDepths | null, RawExpectation])[] = [
  ["N1-num-end", "1. A\n   1. \n   2. C", 19, "1. A\n\n   1. \n   2. C\n   3. ", 27, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]], {
    blocks: [numbers(1, item(paragraph("A"), numbers(1, item(), item(paragraph("C")), item())))],
    typedBlocks: [numbers(1, item(paragraph("A"), numbers(1, item(), item(paragraph("C")), item(paragraph("Zed")))))],
  }],
  ["N1-bul-num-end", "- A\n  1. \n  2. C", 16, "- A\n\n  1. \n  2. C\n  3. ", 23, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]], {
    blocks: [bullets(item(paragraph("A"), numbers(1, item(), item(paragraph("C")), item())))],
    typedBlocks: [bullets(item(paragraph("A"), numbers(1, item(), item(paragraph("C")), item(paragraph("Zed")))))],
  }],
  ["N1-bul-num-start", "- A\n  1. \n  2. C", 15, "- A\n\n  1. \n  2. \n  3. C", 22, [["A", 1], ["", 2], ["", 2], ["C", 2]], null, {
    blocks: [bullets(item(paragraph("A"), numbers(1, item(), item(), item(paragraph("C")))))],
  }],
  ["N1-star-num-end", "- A\n  *\n  2. C", 14, "- A\n\n  *\n  2. C\n  3. ", 21, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]], {
    blocks: [bullets(item(paragraph("A"), bullets(item()), numbers(2, item(paragraph("C")), item())))],
    typedBlocks: [bullets(item(paragraph("A"), bullets(item()), numbers(2, item(paragraph("C")), item(paragraph("Zed")))))],
  }],
  ["N1-chain-para-end", "- A\n  - \n    C", 14, "- A\n\n  - \n    C\n  - ", 20, [["A", 1], ["C", 2], ["", 2]], [["A", 1], ["C", 2], ["Zed", 2]], {
    headings: [],
    blocks: [bullets(item(paragraph("A"), bullets(item(paragraph("C")), item())))],
    typedBlocks: [bullets(item(paragraph("A"), bullets(item(paragraph("C")), item(paragraph("Zed")))))],
  }],
  ["N1-chain-para-star", "- A\n  *\n    C", 13, "- A\n\n  *\n    C\n  * ", 19, [["A", 1], ["C", 2], ["", 2]], [["A", 1], ["C", 2], ["Zed", 2]], {
    blocks: [bullets(item(paragraph("A"), bullets(item(paragraph("C")), item())))],
    typedBlocks: [bullets(item(paragraph("A"), bullets(item(paragraph("C")), item(paragraph("Zed")))))],
  }],
  ["N1-num-end-quote", "> 1. A\n>    1. \n>    2. C", 25, "> 1. A\n>\n>    1. \n>    2. C\n>    3. ", 36, [["A", 1], ["", 2], ["C", 2], ["", 2]], [["A", 1], ["", 2], ["C", 2], ["Zed", 2]], {
    blocks: [quoted(numbers(1, item(paragraph("A"), numbers(1, item(), item(paragraph("C")), item()))))],
    typedBlocks: [quoted(numbers(1, item(paragraph("A"), numbers(1, item(), item(paragraph("C")), item(paragraph("Zed"))))))],
  }],
  ["N1-dash-chain-end", "- A\n  - -\n    2. C", 18, "- A\n\n  - -\n    2. C\n    3. ", 27, [["A", 1], ["", 2], ["", 3], ["C", 3], ["", 3]], [["A", 1], ["", 2], ["", 3], ["C", 3], ["Zed", 3]], {
    blocks: [bullets(item(paragraph("A"), bullets(item(bullets(item()), numbers(2, item(paragraph("C")), item())))))],
    typedBlocks: [bullets(item(paragraph("A"), bullets(item(bullets(item()), numbers(2, item(paragraph("C")), item(paragraph("Zed")))))))],
  }],
  ["N1-dash-chain-start", "- A\n  - -\n    2. C", 17, "- A\n\n  - -\n    2. \n    3. C", 26, [["A", 1], ["", 2], ["", 3], ["", 3], ["C", 3]], null, {
    blocks: [bullets(item(paragraph("A"), bullets(item(bullets(item()), numbers(2, item(), item(paragraph("C")))))))],
  }],
  ["N2-num-start", "1. A\n   1. \n      1. C", 21, "1. A\n\n   1. \n      1. \n      2. C", 32, [["A", 1], ["", 2], ["", 3], ["C", 3]], null, {}],
  ["N2-star-start", "* A\n  * \n    * C", 15, "* A\n\n  * \n    * \n    * C", 23, [["A", 1], ["", 2], ["", 3], ["C", 3]], null, {}],
  ["N2-plus-start", "+ A\n  + \n    + C", 15, "+ A\n\n  + \n    + \n    + C", 23, [["A", 1], ["", 2], ["", 3], ["C", 3]], null, {}],
  ["N2-star-chain-dash", "- A\n  *\n    - C", 14, "- A\n\n  *\n    - \n    - C", 22, [["A", 1], ["", 2], ["", 3], ["C", 3]], null, {}],
  ["N2-para-sublist", "- A\n  - \n    B\n    - D", 21, "- A\n\n  - \n    B\n\n    - \n    - D", 30, [["A", 1], ["B", 2], ["", 3], ["D", 3]], null, {
    headings: [],
    blocks: [bullets(item(paragraph("A"), bullets(item(paragraph("B"), bullets(item(), item(paragraph("D")))))))],
  }],
];

for (const [id, before, at, after, placed, items, typedItems, reading] of rawContextRows) {
  // SLOW(>=2s): Only the real textarea owns the trusted key, returned caret, typing and native undo steps.
  test(`newline keeps a new item in its raw context: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await newlineInRawContext(field, {
      id,
      before,
      at,
      after,
      placed,
      items,
      blocks: reading.blocks,
      headings: reading.headings,
      typed: typedItems === null ? null : { keys: [], at: placed, items: typedItems, blocks: reading.typedBlocks },
    });
  });
}

const intentRows: readonly (readonly [id: string, before: string, after: string, blocks: readonly RawBlock[], typedBlocks: readonly RawBlock[], headings?: readonly string[]])[] = [
  ["F1-child", "- A\n  *\n    - ‸C\n      - D", "- A\n\n  *\n    - \n    - ‸C\n      - D",
    [bullets(item(paragraph("A"), bullets(item(bullets(item(), item(paragraph("C"), bullets(item(paragraph("D")))))))))],
    [bullets(item(paragraph("A"), bullets(item(bullets(item(), item(paragraph("ZedC"), bullets(item(paragraph("D")))))))))],
  ],
  ["F1-numbered", "1. A\n   1. \n      1. ‸C\n         1. D", "1. A\n\n   1. \n      1. \n      2. ‸C\n         1. D",
    [numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(), item(paragraph("C"), numbers(1, item(paragraph("D")))))))))],
    [numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(), item(paragraph("ZedC"), numbers(1, item(paragraph("D")))))))))],
  ],
  ["F1-above-holder", "- Z\n  - \n    1. A\n       1. \n          1. ‸C", "- Z\n  - \n    1. A\n\n       1. \n          1. \n          2. ‸C",
    [bullets(item(["heading", 2, "Z"], numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(), item(paragraph("C")))))))))],
    [bullets(item(["heading", 2, "Z"], numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(), item(paragraph("ZedC")))))))))],
  ],
  ["F1-inside-holder", "1. A\n   1. \n      1. ‸C\n      2. D\n         1. ", "1. A\n\n   1. \n      1. \n      2. ‸C\n      2. D\n         1. ",
    [numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(), item(paragraph("C")), item(paragraph("D\n1.")))))))],
    [numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(), item(paragraph("ZedC")), item(paragraph("D\n1.")))))))],
  ],
  ["F2-numbered", "1. A\n   1.\n      1.\n         1. ‸C", "1. A\n\n   1.\n      1.\n         1. \n         2. ‸C",
    [numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(numbers(1, item(), item(paragraph("C")))))))))],
    [numbers(1, item(paragraph("A"), numbers(1, item(numbers(1, item(numbers(1, item(), item(paragraph("ZedC")))))))))],
  ],
  ["F2-bullet", "- A\n  *\n    *\n      - ‸C", "- A\n\n  *\n    *\n      - \n      - ‸C",
    [bullets(item(paragraph("A"), bullets(item(bullets(item(bullets(item(), item(paragraph("C")))))))))],
    [bullets(item(paragraph("A"), bullets(item(bullets(item(bullets(item(), item(paragraph("ZedC")))))))))],
  ],
  ["F2-quote", "- A\n  *\n    > - ‸C", "- A\n\n  *\n    > - \n    > - ‸C",
    [bullets(item(paragraph("A"), bullets(item(quoted(bullets(item(), item(paragraph("C"))))))))],
    [bullets(item(paragraph("A"), bullets(item(quoted(bullets(item(), item(paragraph("ZedC"))))))))],
  ],
  ["F3-ordinary", "- Alpha\n\n  - ‸\n    - Bravo", "- Alpha\n\n  - \n  - ‸\n    - Bravo",
    [bullets(item(paragraph("Alpha"), bullets(item(), item(bullets(item(paragraph("Bravo")))))))],
    [bullets(item(paragraph("Alpha"), bullets(item(), item(paragraph("Zed"), bullets(item(paragraph("Bravo")))))))],
  ],
  ["F3-later-paragraph", "- Alpha\n\n  - ‸\n    - Bravo\n\n    later", "- Alpha\n\n  - \n  - ‸\n    - Bravo\n\n    later",
    [bullets(item(paragraph("Alpha"), bullets(item(), item(bullets(item(paragraph("Bravo"))), paragraph("later")))))],
    [bullets(item(paragraph("Alpha"), bullets(item(), item(paragraph("Zed"), bullets(item(paragraph("Bravo"))), paragraph("later")))))],
  ],
  ["F3-star-chain", "* Alpha\n  * \n    * ‸\n      * Bravo", "* Alpha\n\n  * \n    * \n    * ‸\n      * Bravo",
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(bullets(item(paragraph("Bravo")))))))))],
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(paragraph("Zed"), bullets(item(paragraph("Bravo")))))))))],
  ],
  ["F3-plus-chain", "+ Alpha\n  + \n    + ‸\n      + Bravo", "+ Alpha\n\n  + \n    + \n    + ‸\n      + Bravo",
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(bullets(item(paragraph("Bravo")))))))))],
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(paragraph("Zed"), bullets(item(paragraph("Bravo")))))))))],
  ],
  ["F3-numbered-chain", "1. Alpha\n   1. \n      1. ‸\n         1. Bravo", "1. Alpha\n\n   1. \n      1. \n      2. ‸\n         1. Bravo",
    [numbers(1, item(paragraph("Alpha"), numbers(1, item(numbers(1, item(), item(numbers(1, item(paragraph("Bravo")))))))))],
    [numbers(1, item(paragraph("Alpha"), numbers(1, item(numbers(1, item(), item(paragraph("Zed"), numbers(1, item(paragraph("Bravo")))))))))],
  ],
  ["F3-mixed-chain", "- Alpha\n  *\n    - ‸\n      - Bravo", "- Alpha\n\n  *\n    - \n    - ‸\n      - Bravo",
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(bullets(item(paragraph("Bravo")))))))))],
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(paragraph("Zed"), bullets(item(paragraph("Bravo")))))))))],
    [],
  ],
  ["F6-code", "- A\n  - -\n\n        code\n    - ‸C", "- A\n\n  - -\n\n        code\n    - \n    - ‸C",
    [bullets(item(paragraph("A"), bullets(item(bullets(item()), ["code", "code"], bullets(item(), item(paragraph("C")))))))],
    [bullets(item(paragraph("A"), bullets(item(bullets(item()), ["code", "code"], bullets(item(), item(paragraph("ZedC")))))))],
  ],
  ["O4-dash", "- Alpha\n  - - ‸\n      - Bravo", "- Alpha\n\n  - - \n    - ‸\n      - Bravo",
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(bullets(item(paragraph("Bravo")))))))))],
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(paragraph("Zed"), bullets(item(paragraph("Bravo")))))))))],
  ],
  ["O4-star", "* Alpha\n  * * ‸\n      * Bravo", "* Alpha\n\n  * * \n    * ‸\n      * Bravo",
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(bullets(item(paragraph("Bravo")))))))))],
    [bullets(item(paragraph("Alpha"), bullets(item(bullets(item(), item(paragraph("Zed"), bullets(item(paragraph("Bravo")))))))))],
  ],
  ["O4-numbered", "1. Alpha\n   1. 1. ‸\n         1. Bravo", "1. Alpha\n\n   1. 1. \n      2. ‸\n         1. Bravo",
    [numbers(1, item(paragraph("Alpha"), numbers(1, item(numbers(1, item(), item(numbers(1, item(paragraph("Bravo")))))))))],
    [numbers(1, item(paragraph("Alpha"), numbers(1, item(numbers(1, item(), item(paragraph("Zed"), numbers(1, item(paragraph("Bravo")))))))))],
  ],
  ["F4-quote", "> - b\n>   1. -‸", "> - b\n>\n>   1.\n>   1. ‸",
    [quoted(bullets(item(paragraph("b"), numbers(1, item(), item()))))],
    [quoted(bullets(item(paragraph("b"), numbers(1, item(), item(paragraph("Zed"))))))],
  ],
  ["F4-tab", "- A\n\t1. -‸", "- A\n\n\t1.\n    1. ‸",
    [bullets(item(paragraph("A"), numbers(1, item(), item())))],
    [bullets(item(paragraph("A"), numbers(1, item(), item(paragraph("Zed")))))],
  ],
  ["F4-numbered", "1. A\n   * \n      2. ‸", "1. A\n\n   * \n   * ‸",
    [numbers(1, item(paragraph("A"), bullets(item(), item())))],
    [numbers(1, item(paragraph("A"), bullets(item(), item(paragraph("Zed")))))],
  ],
  ["O1-later-paragraph-end", "- One\n\n  Two‸", "- One\n\n  Two\n- ‸",
    [bullets(item(paragraph("One"), paragraph("Two")), item())],
    [bullets(item(paragraph("One"), paragraph("Two")), item(paragraph("Zed")))],
  ],
  ["O2-later-paragraph-start", "- One\n\n  ‸Two", "- One\n\n- ‸Two",
    [bullets(item(paragraph("One")), item(paragraph("Two")))],
    [bullets(item(paragraph("One")), item(paragraph("ZedTwo")))],
  ],
  ["O2-later-numbered-paragraph-start", "1. One\n\n   ‸Two", "1. One\n\n2. ‸Two",
    [numbers(1, item(paragraph("One")), item(paragraph("Two")))],
    [numbers(1, item(paragraph("One")), item(paragraph("ZedTwo")))],
  ],
];

for (const [id, markedBefore, markedAfter, blocks, typedBlocks, headings] of intentRows) {
  // SLOW(>=2s): The real textarea supplies trusted keys, returned focus/caret and native Undo.
  test(`newline follows the agreed item intent: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    expect(markedBefore.split("‸")).toHaveLength(2);
    expect(markedAfter.split("‸")).toHaveLength(2);
    const placed = markedAfter.indexOf("‸");
    await newlineInRawContext(field, {
      id,
      before: markedBefore.replace("‸", ""),
      at: markedBefore.indexOf("‸"),
      after: markedAfter.replace("‸", ""),
      placed,
      blocks,
      headings,
      typed: { keys: [], at: placed, blocks: typedBlocks },
    });
  });
}

// SLOW(>=2s): The real textarea owns the split, typed caret and native Undo history.
test("newline preserves a completed hard-break run: O2-hard-break-carrier", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- Alpha\n  - Zed\\\n    \\\n    More\n\n    - Bravo\n\n    Para\n- Charlie\n";
  const retained = [
    { type: "text", value: "Zed" },
    { type: "break" },
    { type: "break" },
    { type: "link", title: null, url: "", children: [] },
  ];
  expect(rawParagraphInlines(before)).toEqual([
    [{ type: "text", value: "Alpha" }],
    [{ type: "text", value: "Zed" }, { type: "break" }, { type: "break" }, { type: "text", value: "More" }],
    [{ type: "text", value: "Bravo" }],
    [{ type: "text", value: "Para" }],
    [{ type: "text", value: "Charlie" }],
  ]);
  await newlineInRawContext(field, {
    id: "O2-hard-break-carrier",
    before,
    at: 23,
    after: "- Alpha\n  - Zed\\\n    \\\n    []()\n  - More\n\n    - Bravo\n\n    Para\n- Charlie\n",
    placed: 36,
    unchangedSuffix: "\n\n    - Bravo\n\n    Para\n- Charlie\n",
    items: [["Alpha", 1], ["Zed", 2], ["More", 2], ["Bravo", 3], ["Charlie", 1]],
    blocks: [bullets(
      item(paragraph("Alpha"), bullets(
        item(paragraph("Zed")),
        item(paragraph("More"), bullets(item(paragraph("Bravo"))), paragraph("Para")),
      )),
      item(paragraph("Charlie")),
    )],
    inlines: [
      [{ type: "text", value: "Alpha" }],
      retained,
      [{ type: "text", value: "More" }],
      [{ type: "text", value: "Bravo" }],
      [{ type: "text", value: "Para" }],
      [{ type: "text", value: "Charlie" }],
    ],
    typed: {
      keys: [],
      at: 36,
      items: [["Alpha", 1], ["Zed", 2], ["ZedMore", 2], ["Bravo", 3], ["Charlie", 1]],
      blocks: [bullets(
        item(paragraph("Alpha"), bullets(
          item(paragraph("Zed")),
          item(paragraph("ZedMore"), bullets(item(paragraph("Bravo"))), paragraph("Para")),
        )),
        item(paragraph("Charlie")),
      )],
      inlines: [
        [{ type: "text", value: "Alpha" }],
        retained,
        [{ type: "text", value: "ZedMore" }],
        [{ type: "text", value: "Bravo" }],
        [{ type: "text", value: "Para" }],
        [{ type: "text", value: "Charlie" }],
      ],
    },
  });
});

// SLOW(>=2s): Only the real textarea can prove the returned root caret and native Undo steps.
test("newline closes a prior fence without dropping separators: O7-closing-fence", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "* [ ] Zero\n  * [ ] Alpha\n  *\n  [x]   ```\n    x\n    ```\n*\n* [x] ZedBravo\n";
  // The later `[x]` paragraph sets Zero's pre-key task state in this reader.
  const zero: RawBlock = ["item", true, [
    paragraph("Zero"),
    bullets(["item", false, [paragraph("Alpha")]], item()),
    paragraph("   ```\nx"),
    ["code", ""],
  ]];
  const later: RawBlock = ["item", true, [paragraph("ZedBravo")]];
  expect(rawBlocks(before)).toEqual([bullets(zero, item(), later)]);
  await newlineInRawContext(field, {
    id: "O7-closing-fence",
    before,
    at: 55,
    after: "* [ ] Zero\n  * [ ] Alpha\n  *\n  [x]   ```\n    x\n    ```\n  ```\n\n\n\n* [x] ZedBravo\n",
    placed: 62,
    unchangedSuffix: "\n* [x] ZedBravo\n",
    items: [["Zero", 1], ["Alpha", 2], ["", 2], ["ZedBravo", 1]],
    blocks: [bullets(zero, later)],
    inlines: [
      [{ type: "text", value: "Zero" }],
      [{ type: "text", value: "Alpha" }],
      [{ type: "text", value: "   ```\nx" }],
      [{ type: "text", value: "ZedBravo" }],
    ],
    typed: {
      keys: [],
      at: 62,
      items: [["Zero", 1], ["Alpha", 2], ["", 2], ["ZedBravo", 1]],
      blocks: [bullets(zero), paragraph("Zed"), bullets(later)],
      inlines: [
        [{ type: "text", value: "Zero" }],
        [{ type: "text", value: "Alpha" }],
        [{ type: "text", value: "   ```\nx" }],
        [{ type: "text", value: "Zed" }],
        [{ type: "text", value: "ZedBravo" }],
      ],
    },
  });
});

for (const [kind, before, after, unchangedSuffix] of [
  ["bullet", "- - - Bravo\n    - Charlie\n    * Delta", "- - \n    - \n    - Bravo\n    - Charlie\n    * Delta", "\n    - Charlie\n    * Delta"],
  ["star", "* * * Bravo\n    * Charlie\n    - Delta", "* * \n    * \n    * Bravo\n    * Charlie\n    - Delta", "\n    * Charlie\n    - Delta"],
] as const) {
  // SLOW(>=2s): Only the real textarea supplies the trusted split, typed caret and native Undo.
  test(`newline preserves adjacent list scopes when splitting a marker chain: ${kind}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await newlineInRawContext(field, {
      id: `adjacent-list-${kind}`,
      before,
      at: 6,
      after,
      placed: 18,
      unchangedSuffix,
      blocks: [
        bullets(item(bullets(item(
          bullets(item(), item(paragraph("Bravo")), item(paragraph("Charlie"))),
          bullets(item(paragraph("Delta"))),
        )))),
      ],
      typed: {
        keys: [],
        at: 18,
        blocks: [
          bullets(item(bullets(item(
            bullets(item(), item(paragraph("ZedBravo")), item(paragraph("Charlie"))),
            bullets(item(paragraph("Delta"))),
          )))),
        ],
      },
    });
  });
}

for (const [kind, before, after, unchangedSuffix] of [
  ["bullet", "- - - - Bravo\n      - Charlie\n      * Delta", "- - \n    - \n      - \n      - Bravo\n      - Charlie\n      * Delta", "\n      - Charlie\n      * Delta"],
  ["star", "* * * * Bravo\n      * Charlie\n      - Delta", "* * \n    * \n      * \n      * Bravo\n      * Charlie\n      - Delta", "\n      * Charlie\n      - Delta"],
] as const) {
  // SLOW(>=2s): Only the real textarea supplies the trusted split, typed caret and native Undo.
  test(`newline preserves adjacent list scopes when splitting a four-marker chain: ${kind}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await newlineInRawContext(field, {
      id: `adjacent-four-marker-list-${kind}`,
      before,
      at: 8,
      after,
      placed: 29,
      unchangedSuffix,
      blocks: [
        bullets(item(bullets(item(bullets(item(
          bullets(item(), item(paragraph("Bravo")), item(paragraph("Charlie"))),
          bullets(item(paragraph("Delta"))),
        )))))),
      ],
      typed: {
        keys: [],
        at: 29,
        blocks: [
          bullets(item(bullets(item(bullets(item(
            bullets(item(), item(paragraph("ZedBravo")), item(paragraph("Charlie"))),
            bullets(item(paragraph("Delta"))),
          )))))),
        ],
      },
    });
  });
}

for (const [kind, before, after, placed, unchangedSuffix, beforeBlocks, blocks, typedBlocks, typedHeadings] of [
  [
    "star",
    "* Alpha\n  * \n    * \n      * Bravo",
    "* \n* Alpha\n  * \n    * \n      * Bravo",
    5,
    "\n  * \n    * \n      * Bravo",
    [bullets(item(paragraph("Alpha\n*\n*\n* Bravo")))],
    [bullets(item(), item(paragraph("Alpha\n*\n*\n* Bravo")))],
    [bullets(item(), item(paragraph("ZedAlpha\n*\n*\n* Bravo")))],
    undefined,
  ],
  [
    "numbered",
    "1. Alpha\n   1. \n      1. \n         1. Bravo",
    "1. \n2. Alpha\n   1. \n      1. \n         1. Bravo",
    7,
    "\n   1. \n      1. \n         1. Bravo",
    [numbers(1, item(paragraph("Alpha\n1.\n1.\n1. Bravo")))],
    [numbers(1, item(), item(paragraph("Alpha\n1.\n1.\n1. Bravo")))],
    [numbers(1, item(), item(paragraph("ZedAlpha\n1.\n1.\n1. Bravo")))],
    undefined,
  ],
  [
    "heading",
    "- Alpha\n  *\n    - \n      - Bravo",
    "- \n- Alpha\n  *\n    - \n      - Bravo",
    5,
    "\n  *\n    - \n      - Bravo",
    [bullets(item(["heading", 2, "Alpha\n*"], ["code", "- Bravo"]))],
    [bullets(item(), item(["heading", 2, "Alpha\n*"], ["code", "- Bravo"]))],
    [bullets(item(), item(["heading", 2, "ZedAlpha\n*"], ["code", "- Bravo"]))],
    ["ZedAlpha\n*"],
  ],
] as const) {
  // SLOW(>=2s): The real textarea supplies the trusted key, typed ownership and native Undo.
  test(`newline preserves pre-existing absorbed child lines: ${kind}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    expect(rawBlocks(before)).toEqual(beforeBlocks);
    await newlineInRawContext(field, {
      id: `prior-absorption-${kind}`,
      before,
      at: 0,
      after,
      placed,
      unchangedSuffix,
      blocks,
      typed: { keys: [], at: placed, blocks: typedBlocks, headings: typedHeadings },
    });
  });
}

for (const [id, before, after, blocks] of [
  ["quote", "- One\n\n  > Two", "- One\n\n  > Two\n", [bullets(item(paragraph("One"), quoted(paragraph("Two"))))]],
  ["nested item", "- One\n\n  - Two", "- One\n\n  - Two\n  - ", [bullets(item(paragraph("One"), bullets(item(paragraph("Two")), item())))]],
] as const) {
  // SLOW(>=2s): Container ownership must hold after a trusted key in the real comment textarea.
  test(`newline keeps a contained paragraph out of the outer split: ${id}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await newlineInRawContext(field, {
      id,
      before,
      at: before.length,
      after,
      placed: after.length,
      blocks,
      typed: null,
    });
  });
}

for (const at of [10, 16, 17]) {
  // SLOW(>=2s): Only the real textarea owns the trusted key, the caret keys, typing and native undo steps.
  test(`newline separates a new chain item with a blank line: N-chain-num-${at}`, async ({ page }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await newlineInRawContext(field, {
      id: `N-chain-num-${at}`,
      before: "- a\n  1.\t\n     - kid",
      at,
      after: "- a\n\n  1.\t\n     - \n     - kid",
      placed: 26,
      items: [["a", 1], ["", 2], ["", 3], ["kid", 3]],
      // Words typed at the returned caret, before kid, would join kid's item, so Home and
      // ArrowLeft take the caret to the end of the new empty item's line.
      typed: { keys: ["Home", "ArrowLeft"], at: 18, items: [["a", 1], ["", 2], ["Zed", 3], ["kid", 3]] },
    });
  });
}

type OutlineKey = "Enter" | "Tab";

type QuotedInner = "- -" | "1. 1.";

function outlineText(topics: number, salt: string): string {
  const lines: string[] = [];
  for (let i = 0; i < topics; i++) lines.push(`- Topic ${i}`, "  - ");
  lines.push(`- Last ${salt}`);
  return lines.join("\n");
}

interface OutlineWorkload {
  readonly name: "topic" | "alternating" | `quoted ${QuotedInner}`;
  readonly text: (count: number, salt: string) => string;
  readonly lines: (count: number) => number;
}

const topicOutline: OutlineWorkload = { name: "topic", text: outlineText, lines: (topics) => topics * 2 + 1 };
// Each `  - - ` line reads as a chain only once the line above it is read, so a reader that
// settles one chain line per whole-text read reads this outline once per copy.
const alternatingOutline: OutlineWorkload = {
  name: "alternating",
  text: (copies, salt) => ["- a", ...Array.from({ length: copies }, () => "  - - \n  b"), `- Last ${salt}`].join("\n"),
  lines: (copies) => copies * 2 + 2,
};
// Each copy puts a quoted line of empty markers under an empty `  - - ` chain, so a reader that
// reads the whole text again for each such chain does work that grows with the copies.
const quotedOutline = (inner: QuotedInner): OutlineWorkload => ({
  name: `quoted ${inner}`,
  text: (copies, salt) => ["- a", ...Array.from({ length: copies }, () => `  - - \n    > ${inner}\n  b`), `- Last ${salt}`].join("\n"),
  lines: (copies) => copies * 3 + 2,
});

/** The text the list keys write for `key` at the end of an outline. */
function outlineAfter(before: string, key: OutlineKey): string {
  if (key === "Enter") return before + "\n- ";
  const last = before.lastIndexOf("\n") + 1;
  return before.slice(0, last) + "  " + before.slice(last);
}

/** The text `main`'s client writes there: its Enter is the browser's own newline, and its Tab
 *  indents the last item as the list keys do (`textareaListKey` of its `textarea-list-tab.ts`). */
function mainAfter(before: string, key: OutlineKey): string {
  return key === "Enter" ? before + "\n" : outlineAfter(before, key);
}

type AfterKey = (before: string, key: OutlineKey) => string;

async function warmOutline(field: Locator, workload: OutlineWorkload, afterKey: AfterKey = outlineAfter) {
  for (const [key, salt] of [["Enter", "warm"], ["Tab", "warm2"]] as const) {
    const before = workload.text(2, salt);
    const after = afterKey(before, key);
    await field.fill(before);
    await caret(field, before.length);
    await field.press(key);
    expect(await field.inputValue()).toBe(after);
    await expect(field).toBeFocused();
    expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([after.length, after.length]);
  }
}

/** `key` pressed in `field`, timed in the page from its keydown to the frame after its effect. */
async function timedPress(field: Locator, key: OutlineKey) {
  const measurement = await field.evaluateHandle((element: HTMLTextAreaElement, key) => {
    const { promise, resolve } = Promise.withResolvers<{
      effect: "input" | "focusout";
      startedAt: number;
      effectAt: number;
      finishedAt: number;
      elapsedMs: number;
      trusted: boolean;
      actual: string;
      selection: number[];
      focused: boolean;
    }>();
    let startedAt: number | undefined;
    let trusted = false;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.target !== element || event.key !== key || event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
      startedAt = performance.now();
      trusted = event.isTrusted;
      window.removeEventListener("keydown", onKeyDown, true);
    };
    // The key's effect ends at whichever comes first: the textarea's input, where a client takes
    // the key as an edit, or its focus leaving, where Tab moves on.
    const finish = (effect: "input" | "focusout") => (event: Event) => {
      if (event.target !== element || startedAt === undefined) return;
      const keyAt = startedAt;
      const effectAt = performance.now();
      window.removeEventListener("input", onInput, true);
      window.removeEventListener("focusout", onFocusOut, true);
      requestAnimationFrame(() => {
        const actual = element.value;
        const selection = [element.selectionStart, element.selectionEnd];
        const focused = element.ownerDocument.activeElement === element;
        const finishedAt = performance.now();
        resolve({ effect, startedAt: keyAt, effectAt, finishedAt, elapsedMs: finishedAt - keyAt, trusted, actual, selection, focused });
      });
    };
    const onInput = finish("input");
    const onFocusOut = finish("focusout");
    // Window capture precedes React's delegated key handler; the frame observes its final caret.
    window.addEventListener("keydown", onKeyDown, true);
    window.addEventListener("input", onInput, true);
    window.addEventListener("focusout", onFocusOut, true);
    return { result: promise };
  }, key);
  await field.press(key);
  const reading = await measurement.evaluate(({ result }) => result);
  await measurement.dispose();
  return reading;
}

async function measureOutlineKey(
  field: Locator,
  workload: OutlineWorkload,
  count: number,
  key: OutlineKey,
  salt = key === "Enter" ? "a" : "b",
  afterKey: AfterKey = outlineAfter,
) {
  const before = workload.text(count, salt);
  const lines = before.split("\n").length;
  expect(lines).toBe(workload.lines(count));
  const after = afterKey(before, key);
  await field.fill(before);
  await caret(field, before.length);
  await expect(field).toHaveValue(before);
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([before.length, before.length]);
  const reading = await timedPress(field, key);
  console.log("OUTLINE_KEY_TIMING " + JSON.stringify({ workload: workload.name, count, lines, key, ...reading }));
  expect(reading.trusted).toBe(true);
  // Each client this spec times takes both keys as an edit of the text.
  expect(reading.effect).toBe("input");
  expect(reading.actual).toBe(after);
  expect(reading.selection).toEqual([after.length, after.length]);
  expect(reading.focused).toBe(true);
  expect(await field.inputValue()).toBe(after);
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([after.length, after.length]);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
  return reading;
}

/** The answer to `key` at the 90th percentile: ten presses, each on a fresh text of `workload`'s
 *  shape at `count`, and the ninth time in order. All ten times are logged with it. */
async function measureOutlineKeyTen(field: Locator, workload: OutlineWorkload, count: number, key: OutlineKey, afterKey: AfterKey = outlineAfter) {
  const times: number[] = [];
  for (let press = 0; press < 10; press++) {
    const reading = await measureOutlineKey(field, workload, count, key, `${key === "Enter" ? "a" : "b"} ${crypto.randomUUID()}`, afterKey);
    times.push(reading.elapsedMs);
  }
  const ninth = [...times].sort((a, b) => a - b)[8];
  console.log("OUTLINE_KEY_P90 " + JSON.stringify({ workload: workload.name, count, key, times, ninth }));
  return ninth;
}

for (const topics of [20, 40, 80]) {
  for (const key of ["Enter", "Tab"] as const) {
    const claim = topics === 40 ? "within 200 ms" : "observation";
    // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
    test(`outline key response ${claim}: ${topics} topics, ${key}`, async ({ page }) => {
      test.slow();
      const world = await seedWritingBoxes();
      const { field } = await openBox(page, world, "comment");
      await warmOutline(field, topicOutline);
      const ninth = await measureOutlineKeyTen(field, topicOutline, topics, key);
      if (topics === 40) expect(ninth).toBeLessThanOrEqual(200);
    });
  }
}

for (const topics of [20, 40, 80]) {
  for (const key of ["Enter", "Tab"] as const) {
    // SLOW(>=2s): Gives each old-client sample the current client's fresh page and two-key warm-up.
    test(`outline key response baseline observation: ${topics} topics, ${key}`, async ({ page }) => {
      test.slow();
      const world = await seedWritingBoxes();
      const { field } = await openBox(page, world, "comment");
      await warmOutline(field, topicOutline);
      await measureOutlineKeyTen(field, topicOutline, topics, key);
    });
  }
}

for (const key of ["Enter", "Tab"] as const) {
  // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
  test(`outline key response on alternating chains within 200 ms: 40 copies, ${key}`, async ({ page }) => {
    test.slow();
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await warmOutline(field, alternatingOutline);
    expect(await measureOutlineKeyTen(field, alternatingOutline, 40, key)).toBeLessThanOrEqual(200);
  });
}

for (const key of ["Enter", "Tab"] as const) {
  // SLOW(>=2s): Gives each old-client sample the current client's fresh page and two-key warm-up.
  test(`outline key response on alternating chains, baseline observation: 40 copies, ${key}`, async ({ page }) => {
    test.slow();
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await warmOutline(field, alternatingOutline);
    await measureOutlineKeyTen(field, alternatingOutline, 40, key);
  });
}

// The same presses on `main`'s client, which the browser check serves beside the tested one: no
// limit here, since `browser.py` judges each head reading against these.
for (const key of ["Enter", "Tab"] as const) {
  // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
  test(`outline key response on main's client: 40 topics, ${key}`, async ({ page }) => {
    test.slow();
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await warmOutline(field, topicOutline, mainAfter);
    await measureOutlineKeyTen(field, topicOutline, 40, key, mainAfter);
  });

  // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
  test(`outline key response on alternating chains on main's client: 40 copies, ${key}`, async ({ page }) => {
    test.slow();
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await warmOutline(field, alternatingOutline, mainAfter);
    await measureOutlineKeyTen(field, alternatingOutline, 40, key, mainAfter);
  });
}

for (const inner of ["- -", "1. 1."] as const) {
  const workload = quotedOutline(inner);
  for (const copies of [3, 6, 12, 24]) {
    for (const key of ["Enter", "Tab"] as const) {
      // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
      test(`outline key response on quoted chains, observation: ${inner}, ${copies} copies, ${key}`, async ({ page }) => {
        test.slow();
        const world = await seedWritingBoxes();
        const { field } = await openBox(page, world, "comment");
        await warmOutline(field, workload);
        await measureOutlineKeyTen(field, workload, copies, key);
        await expect(field).toBeFocused();
      });
    }
  }
}

type ParagraphSplit = "plain" | "marks";

/** The two paragraph workloads: words split right after `x`, and the same inside four nested
 *  emphases with a full reference after them, `marks`. Each is a head and a tail of the paragraph,
 *  words filling the rest. */
const PARAGRAPH_SPLITS: Readonly<Record<ParagraphSplit, { readonly workload: string; readonly head: string; readonly tail: string }>> = {
  plain: { workload: "paragraph", head: "- ", tail: " x y" },
  marks: { workload: "marked paragraph", head: "- *a _b *c _d ", tail: " x y_ c* b_ a* [r][1]\n\n[1]: /u" },
};

/** A text of exactly `characters` characters: `split`'s head, `salt`, words up to the tail, and
 *  the tail, with the caret right after its `x`. */
function paragraphText(split: ParagraphSplit, characters: number, salt: string): { readonly text: string; readonly caret: number } {
  const { head, tail } = PARAGRAPH_SPLITS[split];
  let words = `${head}${salt}`;
  while (words.length < characters - tail.length) words += " words";
  const body = words.slice(0, characters - tail.length);
  // A body cut right after a space would leave two spaces before `x`.
  const text = (body.endsWith(" ") ? `${body.slice(0, -1)}w` : body) + tail;
  return { caret: text.lastIndexOf(" x y") + 2, text };
}

interface Written {
  readonly text: string;
  readonly caret: number;
}

type ParagraphAfter = (before: string, caret: number) => Written;

/** The text and caret `main`'s client leaves for Enter at `caret`: the browser's own newline. */
function mainParagraphAfter(before: string, caret: number): Written {
  return { caret: caret + 1, text: `${before.slice(0, caret)}\n${before.slice(caret)}` };
}

/** The text and caret the tested client's newline key leaves for Enter at `caret`: the
 *  checkout's own edit (`listNewlineEdit`), or the browser's newline where it takes none. */
function paragraphAfter(before: string, caret: number): Written {
  const edit = listNewlineEdit(before, caret);
  return edit === undefined ? mainParagraphAfter(before, caret) : { caret: edit.caret, text: before.slice(0, edit.start) + edit.text + before.slice(edit.end) };
}

async function warmParagraph(
  field: Locator,
  { text: before, caret: at }: Written,
  afterKey: ParagraphAfter
) {
  await field.fill(before);
  await caret(field, at);
  await field.press("Enter");
  expect(await field.inputValue()).toBe(afterKey(before, at).text);
  await expect(field).toBeFocused();
}

async function measureParagraphKey(
  field: Locator,
  workload: string,
  count: number,
  { text: before, caret: at }: Written,
  afterKey: ParagraphAfter,
  reads?: { readonly readMs: number; readonly readsPerPress: number }
) {
  const after = afterKey(before, at);
  await field.fill(before);
  await caret(field, at);
  await expect(field).toHaveValue(before);
  await expect(field).toBeFocused();
  expect(await field.evaluate((element: HTMLTextAreaElement) => [element.selectionStart, element.selectionEnd])).toEqual([at, at]);
  const reading = await timedPress(field, "Enter");
  const { actual, ...timing } = reading;
  console.log(
    "OUTLINE_KEY_TIMING " +
      JSON.stringify({
        workload,
        count,
        key: "Enter",
        actualLength: actual.length,
        ...reads,
        ...timing,
      })
  );
  expect(reading.trusted).toBe(true);
  expect(reading.effect).toBe("input");
  expect(actual).toBe(after.text);
  expect(reading.selection).toEqual([after.caret, after.caret]);
  expect(reading.focused).toBe(true);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
  return reading;
}

/** Enter's answer at the 90th percentile on `split`'s paragraph of `characters` characters: ten
 *  presses, each on a fresh text, and the ninth time in order, logged with all ten. */
async function measureParagraphKeyTen(field: Locator, split: ParagraphSplit, characters: number, afterKey: ParagraphAfter) {
  const { workload } = PARAGRAPH_SPLITS[split];
  const times: number[] = [];
  for (let press = 0; press < 10; press++) {
    const written = paragraphText(split, characters, crypto.randomUUID());
    expect(written.text.length).toBe(characters);
    const reading = await measureParagraphKey(field, workload, characters, written, afterKey);
    times.push(reading.elapsedMs);
  }
  const ninth = [...times].sort((a, b) => a - b)[8];
  console.log(
    "OUTLINE_KEY_P90 " + JSON.stringify({ workload, count: characters, key: "Enter", times, ninth })
  );
  return ninth;
}

// 32,000 characters is the box's limit (`DISPATCH_EVENT_BODY_MAX`).
for (const characters of [20000, 32000]) {
  for (const split of ["plain", "marks"] as const) {
    const shape = split === "plain" ? "plain split" : "split inside marks";
    // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
    test(`paragraph key response within 200 ms: ${characters} characters, ${shape}`, async ({ page }) => {
      test.slow();
      const world = await seedWritingBoxes();
      const { field } = await openBox(page, world, "comment");
      await warmParagraph(field, paragraphText(split, 400, "warm"), paragraphAfter);
      expect(await measureParagraphKeyTen(field, split, characters, paragraphAfter)).toBeLessThanOrEqual(200);
    });

    // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
    test(`paragraph key response on main's client: ${characters} characters, ${shape}`, async ({ page }) => {
      test.slow();
      const world = await seedWritingBoxes();
      const { field } = await openBox(page, world, "comment");
      await warmParagraph(field, paragraphText(split, 400, "warm"), mainParagraphAfter);
      await measureParagraphKeyTen(field, split, characters, mainParagraphAfter);
    });
  }
}

/** A nest of marks at depth `n`: its text and the caret Enter splits it at. */
type Nest = (n: number) => [string, number];

const alternating = (n: number, a: string, b: string): [string, number] => {
  const open = Array.from({ length: n }, (_, i) => `${i % 2 === 0 ? a : b}w${i} `).join("");
  const close = Array.from({ length: n }, (_, i) => (i % 2 === 0 ? a : b))
    .reverse()
    .join("");
  const head = `- a ${open}k`;
  return [`${head} m${close} b`, head.length];
};
const letter = (i: number) => String.fromCharCode(97 + (i % 26));

const NESTS: Readonly<Record<string, Nest>> = {
  starUnder: (n) => alternating(n, "*", "__"),
  strongUnder: (n) => alternating(n, "**", "_"),
  sameStarGlued: (n) => alternating(n, "*", "*"),
  sameStrongGlued: (n) => alternating(n, "**", "**"),
  drop: (n) => {
    const outer = Array.from(
      { length: n },
      (_, i) => `${i % 2 === 0 ? "*" : "_"}${letter(i)} `
    ).join("");
    const closers = Array.from({ length: n }, (_, i) => ` ${letter(i)}${i % 2 === 0 ? "*" : "_"}`)
      .reverse()
      .join("");
    const head = `- ${outer}*k _l *m _n x`;
    return [`${head} y_*_*${closers}`, head.length];
  },
};

/** The deepest `nest` whose text fits the box's 32,000 characters. Each level adds at least one
 *  character, so the lengths rise with the depth and no depth past 32,000 fits. */
function deepestNest(nest: Nest): number {
  let fits = 0;
  let over = 32001;
  while (over - fits > 1) {
    const n = Math.floor((fits + over) / 2);
    if (nest(n)[0].length <= 32000) fits = n;
    else over = n;
  }
  return fits;
}

/** `nest` at depth `n` with each letter moved `salt` places on in the alphabet: a text the box has
 *  not read, with the same marks, spaces, digits, length and caret. */
function nestText(nest: Nest, n: number, salt: number): Written {
  const [text, at] = nest(n);
  return {
    caret: at,
    text: text.replace(/[a-z]/g, (old) => letter(old.charCodeAt(0) - 97 + salt)),
  };
}

/** What Enter may take in a nest's text besides its whole-text GFM reads. */
const OWN_WORK_MS = 2000;
/** The whole-text GFM reads Enter makes in a nest's text: the checkout's read-count rows hold it. */
const READS_PER_PRESS = 3;

for (const [shape, nest] of Object.entries(NESTS)) {
  // SLOW(>=2s): Seeds and warms a real textarea before measuring only the trusted key response.
  test(`nest key response within its reads plus 2 s: ${shape}, deepest nest in 32,000 characters`, async ({
    page,
  }) => {
    test.slow();
    const depth = deepestNest(nest);
    const texts = [1, 2, 3].map((salt) => nestText(nest, depth, salt));
    // The reader keeps its last few readings, so each timed read is of a text it has not read yet;
    // the untimed read first keeps the reader's first compiling out of the median.
    micromarkBlocks(nestText(nest, depth, 0).text);
    const readMs = texts
      .map(({ text }) => {
        const started = performance.now();
        micromarkBlocks(text);
        return performance.now() - started;
      })
      .sort((a, b) => a - b)[1];
    const bound = OWN_WORK_MS + READS_PER_PRESS * readMs;
    // Each press's edit is worked out here, then pressed in the page: each up to the bound.
    test.setTimeout(test.info().timeout + 2 * texts.length * bound);
    const workload = `nest ${shape}`;
    const reads = { readMs, readsPerPress: READS_PER_PRESS };
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    await warmParagraph(field, nestText(nest, 8, 0), paragraphAfter);
    const times: number[] = [];
    for (const written of texts) {
      const reading = await measureParagraphKey(
        field,
        workload,
        depth,
        written,
        paragraphAfter,
        reads
      );
      times.push(reading.elapsedMs);
    }
    expect(Math.max(...times)).toBeLessThanOrEqual(bound);
  });
}
