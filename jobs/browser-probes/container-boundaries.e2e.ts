/** @stack real */
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmItems, type MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { expect, test } from "./test";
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
  { label: "Tab keeps an empty quote tab", key: "Tab", before: "- old\n- move\n  >\t", at: 12, item: 1, delta: 1, last: "    >\t", placed: 14 },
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
      if (index === movedStart) return [words, scenario.delta > 0 ? "z" : null, depth + scenario.delta, checked];
      return [words, parent, depth + scenario.delta, checked];
    });
    expect(gfmItems(after)).toEqual(expected);
    expect(after.slice(0, firstMoved)).toBe(scenario.before.slice(0, firstMoved));
    if ("literal" in scenario) expect(after).toContain(scenario.literal);
    if ("last" in scenario) expect(after.split("\n").at(-1)).toBe(scenario.last);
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
