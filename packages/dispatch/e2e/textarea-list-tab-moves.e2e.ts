/** @stack real
 * Dispatch serves the comment box, and a real browser takes its list keys: where Tab, Shift+Tab
 * and the newline key leave the caret, what they do on a line no list item holds, and which items
 * Tab and Shift+Tab move over a selection. */
import { expect, test } from "./textarea-list-test";
import { caret, expectCaret, expectSelected, openBox, select } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

// SLOW(>=2s): Opens a real comment and presses Tab, Shift+Tab and Enter with the caret before an
// item's bold words, inside an autolink and inside a numbered marker, and Tab with the caret at
// the line start of a first item whose words open bold. Tab and Shift+Tab move the item the caret
// stands in. A caret inside the words, at their start before `**` included, stays where it was,
// moved only by the indent the key adds or takes away; one before the words on their line, at the
// line's start or in the marker, goes where the document editor's stands when the key moves the
// item: at the start of the words, past the opening delimiters of the marks they open with. Where
// the key moves nothing, as Tab on a list's first item, the caret stays where it was. The newline
// key there still puts its caret where the editor's stands: past the opening delimiters of the new
// item's words, before an autolink the split leaves whole, and at the start of the new item's
// words. `|` marks the caret before and after each key.
test("comment: Tab and Shift+Tab keep a caret inside the words and move one before them to their start, and the newline key puts it where the editor's stands", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  for (const [key, before, after] of [
    ["Tab", "- Alpha\n- |**Bravo**", "- Alpha\n  - |**Bravo**"],
    ["Shift+Tab", "- Alpha\n  - |**Bravo**", "- Alpha\n- |**Bravo**"],
    ["Enter", "- Alpha\n- |**Bravo**", "- Alpha\n- \n- **|Bravo**"],
    ["Tab", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n  - a <ht|tps://example.com>"],
    ["Shift+Tab", "- Alpha\n  - a <ht|tps://example.com>", "- Alpha\n- a <ht|tps://example.com>"],
    ["Enter", "- Alpha\n- a <ht|tps://example.com>", "- Alpha\n- a \n- |<https://example.com>"],
    ["Tab", "1. Alpha\n2|. Bravo", "1. Alpha\n   1. |Bravo"],
    ["Shift+Tab", "1. Alpha\n   1|. Bravo", "1. Alpha\n1. |Bravo"],
    ["Enter", "1. Alpha\n2|. Bravo", "1. Alpha\n2. \n3. |Bravo"],
    ["Tab", "|- **Bold text** Alpha", "|- **Bold text** Alpha"],
    ["Tab", "- |**Bold text** Alpha", "- |**Bold text** Alpha"],
  ] as const) {
    await field.fill(before.replace("|", ""));
    await caret(field, before.indexOf("|"));
    await field.press(key);
    await expect(field).toHaveValue(after.replace("|", ""));
    await expectCaret(field, after.indexOf("|"));
  }
});

// SLOW(>=2s): Opens a real comment and presses Tab, Shift+Tab and Enter in lines of a list item
// that are not its own paragraph: the header and body cells of a table inside an item with an
// item after it, a header cell on an item's marker line where the table starts, at the first level
// and in a sublist, and a heading, a quote and fenced code that start on an item's marker line. A
// line of a table, a heading, a quote or code is no list item line: the keys do what they do
// outside a list. Tab and Shift+Tab move the focus and change nothing, and Enter is the browser's
// own new line at the caret.
test("comment: in a table, heading, quote or code inside a list item, Tab and Shift+Tab move the focus and Enter adds a new line", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const inItem = "- Alpha\n\n  | a | b |\n  | - | - |\n  | c | d |\n- Bravo";
  const onMarker = "- | a | b |\n  | - | - |\n  | c | d |\n- Bravo";
  const nested = "- Alpha\n  - | a | b |\n    | - | - |\n- Bravo";
  const heading = "- Alpha\n- # Title more\n- Bravo";
  const quote = "- Alpha\n- > a b\n- Bravo";
  const code = "- Alpha\n- ```js\n  code\n  ```\n- Bravo";
  for (const [text, at] of [
    [inItem, inItem.indexOf("a |") + 1],
    [inItem, inItem.indexOf("c |") + 1],
    [onMarker, onMarker.indexOf("a |") + 1],
    [nested, nested.indexOf("a |") + 1],
    [heading, heading.indexOf(" more")],
    [quote, quote.indexOf(" b")],
    [code, code.indexOf("js")],
  ] as const) {
    for (const key of ["Tab", "Shift+Tab"]) {
      await field.fill(text);
      await caret(field, at);
      await field.press(key);
      await expect(field).not.toBeFocused();
      await expect(field).toHaveValue(text);
    }
    await field.fill(text);
    await caret(field, at);
    await field.press("Enter");
    await expect(field).toHaveValue(`${text.slice(0, at)}\n${text.slice(at)}`);
    await expectCaret(field, at + 1);
    await expect(field).toBeFocused();
  }
});

// SLOW(>=2s): Opens a real comment and moves a selection of two list items in and out.
// A selection that touches two items moves both, as the document editor moves them, and keeps
// the same words selected; one undo takes back the last press.
test("comment: Tab and Shift+Tab move every list item a selection touches", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const flat = "- One\n- Two\n- Three";
  const nested = "- One\n  - Two\n  - Three";
  await field.fill(flat);
  await select(field, flat.indexOf("Two"), flat.length);
  await field.press("Tab");
  await expect(field).toHaveValue(nested);
  await expectSelected(field, nested.indexOf("Two"), nested.length);
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(flat);
  await expectSelected(field, flat.indexOf("Two"), flat.length);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(nested);
});

// SLOW(>=2s): Opens a real comment and presses Tab and Shift+Tab on a selection from a first item.
// Tab leaves a list's first item in place and moves the selected items after it under it, as the
// document editor does, and Shift+Tab moves them back. A selection inside the first item alone
// moves nothing, and the key still keeps the focus and adds no undo step.
test("comment: Tab on a selection that starts on a list's first item moves the items after it", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const flat = "- One\n- Two\n- Three";
  const nested = "- One\n  - Two\n  - Three";
  await field.fill(flat);
  await select(field, flat.indexOf("One"), flat.length);
  await field.press("Tab");
  await expect(field).toHaveValue(nested);
  await expectSelected(field, nested.indexOf("One"), nested.length);
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(flat);
  await expectSelected(field, flat.indexOf("One"), flat.length);
  await select(field, flat.indexOf("One"), flat.indexOf("One") + "One".length);
  await field.press("Tab");
  await expect(field).toHaveValue(flat);
  await expectSelected(field, flat.indexOf("One"), flat.indexOf("One") + "One".length);
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(nested);
});

// SLOW(>=2s): Opens a real comment and moves a selection over items at two depths in and out.
// Tab leaves the selected first item of a sublist in place and moves the next selected item, with
// its child, under the item before it. Shift+Tab then lifts both selected items out of their
// sublist, and the child stays under its item. One undo takes back the Shift+Tab.
test("comment: Tab and Shift+Tab on a selection over items at different depths move what the editor moves", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- One\n  - Two\n- Three\n  - Four";
  const indented = "- One\n  - Two\n  - Three\n    - Four";
  const outdented = "- One\n- Two\n- Three\n  - Four";
  const words = (text: string): [number, number] => [
    text.indexOf("Two"),
    text.indexOf("Three") + "Three".length,
  ];
  await field.fill(before);
  await select(field, ...words(before));
  await field.press("Tab");
  await expect(field).toHaveValue(indented);
  await expectSelected(field, ...words(indented));
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(outdented);
  await expectSelected(field, ...words(outdented));
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(indented);
});
