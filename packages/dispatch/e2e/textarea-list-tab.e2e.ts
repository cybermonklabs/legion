/** @stack real
 * Dispatch stores or sends the actual Markdown written in each box, while a real browser
 * preserves native insertText undo and focus. These rows press Tab and Shift+Tab: in each box,
 * at a caret, and over a selection, beside the document editor's same keys. */
import { markdownItems } from "../web/src/__tests__/markdown-list-items";
import { createIssue } from "./api";
import { documentEditor, openSpec, placeCaretIn } from "./editor";
import { listItems, selectionInEditor } from "./list-items";
import { refPicker } from "./ref-picker";
import { expect, test } from "./test";
import {
  boxes,
  caret,
  expectCaret,
  expectSelected,
  expectSent,
  openBox,
  select,
  sendsOnEnter,
} from "./textarea-lists";
import { SESSION, seedWritingBoxes } from "./writing-boxes";

const lists = [
  { kind: "bullet", parent: "- ", child: "- ", target: "- ", width: 2 },
  { kind: "numbered", parent: "10. ", child: "1. ", target: "11. ", width: 4 },
  { kind: "task", parent: "- [ ] ", child: "- [x] ", target: "- [ ] ", width: 2 },
] as const;

for (const box of boxes) {
  for (const list of lists) {
    // SLOW(>=2s): Opens the real writing surface, edits and undoes lists, then reads its stored or delivered write.
    test(`${box}: ${list.kind} list keys, native undo, exit and sent Markdown`, async ({
      page,
    }, info) => {
      const world = await seedWritingBoxes();
      const { field, scope } = await openBox(page, world, box);
      const indent = " ".repeat(list.width);
      const source = `${list.parent}Parent\n${indent}${list.child}Child\n${list.target}Target`;
      const nested = source.replace(`\n${list.target}Target`, `\n${indent}${list.target}Target`);
      const at = source.indexOf("Target") + 3;
      await field.fill(source);
      await caret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(nested);
      await expectCaret(field, at + list.width);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(source);
      // Native undo restores the replaced range's selection. Place the next caret explicitly.
      await caret(field, at);
      await field.press("Tab");
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);
      await expectCaret(field, at);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(nested);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);

      // Neither boundary no-op lets the next typed letter reach a page shortcut.
      for (const [key, offset] of [
        ["Tab", source.indexOf("Parent") + 3],
        ["Shift+Tab", at],
      ] as const) {
        await caret(field, offset);
        await field.press(key);
        await expect(field).toHaveValue(source);
        await expectCaret(field, offset);
      }
      const subtree = `${source}\n${indent}${list.child}Descendant\n${indent}continuation`;
      const moved = `${nested}\n${indent}${indent}${list.child}Descendant\n${indent}${indent}continuation`;
      await field.fill(subtree);
      await caret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(moved);
      await expectCaret(field, at + list.width);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(subtree);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(moved);

      // The box's newline key alone makes the new empty item: Enter, or Shift+Enter where Enter
      // sends. Shift+Tab leaves an item at the first level where it is, and Tab nests it.
      const newline = sendsOnEnter(box) ? "Shift+Enter" : "Enter";
      await field.fill(`${list.parent}Parent`);
      await field.press("End");
      await field.press(newline);
      await expect(field).toHaveValue(`${list.parent}Parent\n${list.target}`);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(`${list.parent}Parent\n${list.target}`);
      await expect(field).toBeFocused();
      await field.press("Tab");
      const nestedEmptyMarker = list.target.replace(/^\d+/, "1");
      const nestedEmpty = `${list.parent}Parent\n${indent}${nestedEmptyMarker}`;
      await expect(field).toHaveValue(nestedEmpty);
      await expect(field).toBeFocused();
      // Right after its parent's words CommonMark can read a bare nested marker as more of those
      // words, yet the newline key still moves the empty item out to the first level, as Shift+Tab
      // does, with the number Shift+Tab gives it. On the empty item there the key ends the list:
      // the marker goes, and a blank line parts the line from Parent. Each key is an undo step of
      // its own.
      const lifted = `${list.parent}Parent\n${nestedEmptyMarker}`;
      const ended = `${list.parent}Parent\n\n`;
      await field.press(newline);
      await expect(field).toHaveValue(lifted);
      await expectCaret(field, lifted.length);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(nestedEmpty);
      // Undo selects again the text the key replaced, so the caret goes back to the item's end.
      await caret(field, nestedEmpty.length);
      await field.press(newline);
      await expect(field).toHaveValue(lifted);
      await field.press(newline);
      await expect(field).toHaveValue(ended);
      await expectCaret(field, ended.length);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(lifted);

      for (const key of ["Tab", "Shift+Tab"]) {
        await field.fill("Plain text");
        await field.focus();
        await field.press(key);
        await expect(field).not.toBeFocused();
        await expect(field).toHaveValue("Plain text");
      }
      for (const key of ["Tab", "Shift+Tab"]) {
        await field.fill(source);
        await caret(field, at);
        await field.press("Control+m");
        await field.press(key);
        await expect(field).not.toBeFocused();
        await expect(field).toHaveValue(source);
      }
      if (box !== "message") {
        await field.fill("- Parent\n- ");
        await field.pressSequentially("@zephyr");
        await expect(refPicker(page).getByRole("option", { name: /^Zephyr bot/ })).toBeVisible();
        await field.press("Tab");
        const mention = `- Parent\n- [@${SESSION.title}](dispatch://agent/${SESSION.session_id})`;
        await expect(field).toHaveValue(box === "agent live composer" ? `${mention} ` : mention);
        await expect(field).toBeFocused();
      }
      if (box === "ask answer") {
        await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
      }
      await field.fill(source);
      await caret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(nested);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(nested);
      // A rerender after blur must keep the browser's undo in React/assistant-ui's draft.
      await field.blur();
      await field.focus();
      await expect(field).toHaveValue(nested);
      await caret(field, at + list.width);
      await field.press("Shift+Tab");
      await expect(field).toHaveValue(source);
      await expectCaret(field, at);
      await field.press("Tab");
      await expect(field).toHaveValue(nested);
      await expectCaret(field, at + list.width);
      const screenshot = info.outputPath(`${box.replaceAll(" ", "-")}-${list.kind}.png`);
      await page.screenshot({ path: screenshot });
      await expectCaret(field, at + list.width);
      await info.attach("List edit", { contentType: "image/png", path: screenshot });
      await expectSent(page, world, box, field, nested);
    });
  }
}

// SLOW(>=2s): Opens a real comment and moves a bare marker, with no space after it, in and out.
// Nested on the line after its parent's words, `-` is no list item to CommonMark but a heading's
// underline. Tab leaves the caret at the start of that empty item, so it writes the space after
// the marker, where the newline key leaves it, and words typed there are the item's. Shift+Tab
// still outdents it, rather than letting the browser move the focus out.
test("Tab and Shift+Tab move a bare marker and keep the focus", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const source = "- Parent\n-";
  const nested = "- Parent\n  - ";
  const outdented = "- Parent\n- ";
  await field.fill(source);
  await caret(field, source.length);
  await field.press("Tab");
  await expect(field).toHaveValue(nested);
  await expectCaret(field, nested.length);
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(outdented);
  await expectCaret(field, outdented.length);
});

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

// SLOW(>=2s): Opens a real document and a real comment, and in each one extends a caret at the
// start of Two's words with Shift+ArrowDown, which ends the selection where Three's words start.
// The selection holds none of Three's words, so the document editor moves Two alone; the comment
// box moves the same items, keeps the focus, and one undo takes back the key.
for (const [key, before, editorMoved, textareaMoved] of [
  [
    "Tab",
    "- One\n- Two\n- Three\n- Four",
    [
      ["One", null],
      ["Two", "One"],
      ["Three", null],
      ["Four", null],
    ],
    "- One\n  - Two\n- Three\n- Four",
  ],
  [
    "Shift+Tab",
    "- One\n  - Two\n  - Three\n- Four",
    [
      ["One", null],
      ["Two", null],
      ["Three", "Two"],
      ["Four", null],
    ],
    "- One\n- Two\n  - Three\n- Four",
  ],
] as const) {
  test(`comment: ${key} after Shift+ArrowDown from an item's first word moves what the editor moves`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { key: issue } = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: `Arrow boundary ${key}`,
    });
    await openSpec(page, issue, "Four");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "before", "Two");
    await page.keyboard.press("Shift+ArrowDown");
    await page.keyboard.press(key);
    expect(await listItems(editor)).toEqual(editorMoved);
    await expect(editor).toBeFocused();

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("Two"));
    await field.press("Shift+ArrowDown");
    await expectSelected(field, before.indexOf("Two"), before.indexOf("Three"));
    await field.press(key);
    await expect(field).toHaveValue(textareaMoved);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

for (const [key, before, moved] of [
  ["Tab", "- One\n- Two\n- Three", "- One\n  - Two\n- Three"],
  ["Shift+Tab", "- One\n  - Two\n- Three", "- One\n- Two\n- Three"],
] as const) {
  // SLOW(>=2s): Opens a real spec and a real comment, presses the key in each one and compares
  // their items. The document editor has no selectable marker, so the comment box reads both ends
  // of a selection from the start of Two's line to the start of Two's words as standing at those
  // words, and moves Two as the editor does with its caret there. The box keeps the focus, and
  // one undo takes back the key.
  test(`comment: ${key} on a selection of only Two's marker moves what the editor moves`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { key: issue } = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: `Marker selection ${key}`,
    });
    await openSpec(page, issue, "Three");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "before", "Two");
    await page.keyboard.press(key);
    const editorItems = await listItems(editor);
    await expect(editor).toBeFocused();

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await select(field, before.indexOf("\n") + 1, before.indexOf("Two"));
    await field.press(key);
    await expect(field).toHaveValue(moved);
    // CommonMark reads the box's Markdown as the editor's items; it reads no item numbers.
    expect(markdownItems(moved)).toEqual(editorItems.map((item) => item.slice(0, 2)));
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  });
}

// SLOW(>=2s): Opens a real spec and a real comment, and presses Tab on a selection in each one.
// The comment box's selection runs from inside One's words to inside Two's marker, and the
// editor's from the same place in One's words to the start of Two's words. Neither holds any of
// Two's words, so each moves One alone. The row passes whether or not the box reads an end
// inside a marker as standing at the start of that item's words, and guards that this reading
// does not pull Two in.
test("comment: Tab on a selection from One's words into Two's marker moves One alone, as the editor does", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const before = "- Zero\n- One\n- Two\n- Three";
  const { key: issue } = await createIssue({
    project: "CORE",
    spec: `${before}\n`,
    title: "Selection into a marker",
  });
  await openSpec(page, issue, "Three");
  const editor = documentEditor(page);
  // After One's first letter, then over its two other letters and the line break to Two's words.
  await placeCaretIn(editor, "after", "O");
  for (let press = 0; press < 3; press += 1) await page.keyboard.press("Shift+ArrowRight");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["One", 1], focus: ["Two", 0] });
  await page.keyboard.press("Tab");
  const editorItems = await listItems(editor);
  await expect(editor).toBeFocused();

  const moved = "- Zero\n  - One\n- Two\n- Three";
  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await select(field, before.indexOf("One") + 1, before.indexOf("- Two") + 1);
  await field.press("Tab");
  await expect(field).toHaveValue(moved);
  expect(markdownItems(moved)).toEqual(editorItems.map((item) => item.slice(0, 2)));
  await expect(field).toBeFocused();
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);
});

for (const [kind, before, after, editorItems] of [
  [
    "bullet",
    "- Parent\n  - First\n  - \n  - Tail",
    "- Parent\n- First\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "numbered",
    "1. Parent\n   1. First\n   2. \n   3. Tail",
    "1. Parent\n1. First\n   1. \n   2. Tail",
    [
      ["Parent", null, 1],
      ["First", null, 2],
      ["", "First", 1],
      ["Tail", "First", 2],
    ],
  ],
] as const) {
  // SLOW(>=2s): Opens a real spec and comment, compares their Shift+Tab and typed items, and
  // takes back the comment's key with one undo.
  test(`comment: Shift+Tab adopts an empty ${kind} item as the document editor does`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { key: issue } = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: `Adopted empty ${kind} item`,
    });
    await openSpec(page, issue, "Tail");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "after", "Fir");
    await page.keyboard.press("Shift+Tab");
    const movedItems = await listItems(editor);
    expect(movedItems).toEqual(editorItems);
    await placeCaretIn(editor, "before", "Tail");
    await page.keyboard.press("ArrowUp");
    expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
    await page.keyboard.insertText("Zed");
    const typedItems = await listItems(editor);
    expect(typedItems).toEqual(
      editorItems.map((item) => (item[0] === "" ? ["Zed", ...item.slice(1)] : item))
    );

    const { field } = await openBox(page, world, "comment");
    await field.fill(before);
    await caret(field, before.indexOf("First") + 3);
    await field.press("Shift+Tab");
    await expect(field).toHaveValue(after);
    await expect(field).toBeFocused();
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);

    // Difference (2) leaves no blank before the box's empty marker. Once it holds words,
    // CommonMark and the editor must read the same items again.
    await caret(field, before.indexOf("First") + 3);
    await field.press("Shift+Tab");
    await expect(field).toHaveValue(after);
    const emptyStart = after.indexOf("\n", after.indexOf("First")) + 1;
    const emptyEnd = after.indexOf("\n", emptyStart);
    await caret(field, emptyEnd);
    await page.keyboard.insertText("Zed");
    await expect(field).toHaveValue(`${after.slice(0, emptyEnd)}Zed${after.slice(emptyEnd)}`);
    expect(markdownItems(await field.inputValue())).toEqual(
      typedItems.map((item) => item.slice(0, 2))
    );
    await expect(field).toBeFocused();
  });
}

// SLOW(>=2s): Opens the real decline dialog and presses Tab in plain text, outside any list.
// Outside a list, Tab moves from the note to Cancel.
test("decline note: Tab from plain text reaches Cancel", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "decline note");
  await field.fill("Plain text");
  await field.focus();
  await field.press("Tab");
  await expect(scope.getByRole("button", { exact: true, name: "Cancel" })).toBeFocused();
});
