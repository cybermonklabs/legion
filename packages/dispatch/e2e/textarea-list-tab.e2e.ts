/** @stack real
 * Dispatch stores or sends the actual Markdown written in each box, while a real browser
 * preserves native insertText undo and focus. These rows press Tab and Shift+Tab: in each box,
 * at a caret, and over a selection, beside the document editor's same keys, and send or store
 * each box's body as written. */
import { markdownItems } from "../web/src/__tests__/markdown-list-items";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createIssue,
  getArtifactText,
  getAsk,
  getComment,
  getMessage,
  listAgentMessages,
  userHeaders,
} from "./api";
import { sendAskBack } from "./ask-card";
import {
  barAction,
  composer,
  documentEditor,
  marginCard,
  openSpec,
  placeCaretIn,
  selectEditorText,
} from "./editor";
import { askCard } from "./inbox-pane";
import { withIssuePage } from "./issue-page-option";
import { openedRecord, recordBox, threadsPath } from "./issue-page-threads";
import { answerTo, keptWrites, watchWrites, watchWritesUnder } from "./keyed-writes";
import { listItems, selectionInEditor } from "./list-items";
import { refPicker } from "./ref-picker";
import { setExpanded } from "./settled";
import { expect, type Locator, type Page, type Response, test } from "./test";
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
import { ANCHOR, type BoxWorld, SESSION, seedWritingBoxes } from "./writing-boxes";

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

// Each box below sends the text of its field as written, sends nothing for whitespace alone, and
// still acts on a command after leading whitespace. A body's opening indent carries meaning: four
// columns open indented code, and fewer set a list's indent.
const CODE = "\n    code\n1) b  \n";
const LIST = "   - a\n   - b";
const BTW = " /btw x";
const SLASH = " /compact";
const SHELL = " !ls";
const BLANK = " \n\t\n ";

/** What a read sends to be served the tree of each stored text it reads. */
const TREES = { headers: { "Dispatch-Trees": "1" } };

/** The world's session, writing as the agent it is. */
const AGENT = { actor: { id: SESSION.session_id, kind: "session" as const }, as: "agent" as const };

function listItem(words: string) {
  return { content: [{ content: [words], type: "paragraph" }], type: "list_item" };
}

/** How CODE reads: a code block `code`, then an ordered list from 1 whose one item is `b`. Without
 *  its opening indent, `code` is a paragraph. */
const CODE_TREE = {
  content: [
    { content: ["code"], type: "code_block" },
    { content: [listItem("b")], order: 1, type: "ordered_list" },
  ],
  type: "doc",
};

/** How LIST reads: one bullet list of `a` and `b`, neither inside the other. Without its opening
 *  indent, `b` is a list inside `a`. */
const LIST_TREE = {
  content: [{ content: [listItem("a"), listItem("b")], type: "bullet_list" }],
  type: "doc",
};

/** A node of a tree Dispatch serves a stored text as (pmdoc.ReadForDisplay), as far as these rows
 *  read one. */
interface TreeNode {
  readonly attrs?: { readonly order?: unknown };
  readonly content?: readonly TreeNode[];
  readonly text?: string;
  readonly type: string;
}

/** What a served tree reads as: each text node's words, and each other node's type, an ordered
 *  list's first number, and what the node holds. The tree leaves out an ordered list's `order`
 *  where it is 1, the default (`orderedListFields` in packages/envoy/internal/dispatch/pmdoc). */
function readingOf(tree: unknown): unknown {
  if (typeof tree !== "object" || tree === null) return tree;
  const node = tree as TreeNode;
  if (node.type === "text") return node.text;
  return {
    ...(node.content === undefined ? {} : { content: node.content.map(readingOf) }),
    ...(node.type === "ordered_list" ? { order: node.attrs?.order ?? 1 } : {}),
    type: node.type,
  };
}

/** Holds a stored text to `written`, and the tree Dispatch serves it as to `reading`. */
function expectStored(text: unknown, tree: unknown, written: string, reading: unknown): void {
  expect(text, "the stored text").toBe(written);
  expect(readingOf(tree), "the tree Dispatch serves the stored text as").toEqual(reading);
}

/** Pastes `text` from the clipboard at the caret of `field`, as a reader's paste puts it there:
 *  every space and line break at its ends with it. */
async function pasteAtCaret(field: Locator, text: string): Promise<void> {
  const page = field.page();
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate((value) => navigator.clipboard.writeText(value), text);
  await field.press("ControlOrMeta+V");
}

/** Pastes `text` over everything `field` holds. */
async function pasteOver(field: Locator, text: string): Promise<void> {
  await field.press("ControlOrMeta+A");
  await pasteAtCaret(field, text);
  await expect(field).toHaveValue(text);
}

/** Presses `control`, which refuses the press. Playwright waits for an `aria-disabled` control to
 *  be pressable, so the press is forced: the press is the claim. */
async function pressRefused(control: Locator): Promise<void> {
  await expect(control).toHaveAttribute("aria-disabled", "true");
  await control.scrollIntoViewIfNeeded();
  await control.click({ force: true });
}

/** Waits past where a press that sends would have shown its request. */
async function pastAnySend(page: Page): Promise<void> {
  // Nothing being sent cannot be awaited: a press that sends does so in the task of its gesture,
  // so half a second of real time is many frames past where its request would show.
  await page.waitForTimeout(500);
}

/** The id of what a write made, from Dispatch's answer to it. */
async function createdId(answer: Promise<Response>): Promise<string> {
  const response = await answer;
  expect(response.ok(), `the answer to ${new URL(response.url()).pathname}`).toBe(true);
  const { id } = (await response.json()) as { readonly id: string };
  return id;
}

/** The message `id` among those sent to the world's session, as Dispatch serves it. */
async function sessionMessage(id: string) {
  const rows = await listAgentMessages(SESSION.session_id, TREES);
  return rows.find((row) => row.message.id === id)?.message;
}

/** The route of a comment's body as its editor reads and saves it. */
function commentBodyPath(id: string): string {
  return `/api/v2/comments/${id}/body`;
}

interface CommentBody {
  readonly blocks: readonly { readonly id: string; readonly text: string }[] | null;
  readonly body: string;
}

/** The comment's body, and each block's id and words, as its body route answers them. */
async function readCommentBody(id: string): Promise<CommentBody> {
  const response = await fetch(new URL(commentBodyPath(id), baseUrl), {
    headers: { ...(await userHeaders("alice")), ...TREES.headers },
  });
  expect(response.status, `GET ${commentBodyPath(id)}`).toBe(200);
  return (await response.json()) as CommentBody;
}

/** The Edit of the reader's own comment in the spec's margin (`margin-comment-edit` in
 *  e2e/writing-drivers.ts), once the editor has read the comment's body: Save waits for that read,
 *  and is named Save only once it is in. */
async function editAnchored(page: Page, world: BoxWorld) {
  await openSpec(page, world.host, ANCHOR);
  const card = marginCard(page, world.anchored);
  const toggle = card.getByRole("button", { expanded: false }).first();
  await setExpanded("the margin thread", toggle, "open", card);
  await card.getByRole("button", { exact: true, name: "Edit" }).click();
  const field = card.getByRole("textbox", { name: "Edit comment" });
  const save = card.getByRole("button", { exact: true, name: "Save" });
  await expect(field).toBeVisible();
  await expect(save).toBeVisible();
  return { card, field, save };
}

/** The margin's compose opened as an ask over the spec's anchor paragraph (`margin-composer` and
 *  `ask-option-description` in e2e/writing-drivers.ts). The kind switch above the field holds a
 *  control named Ask too, so the submit is the last. */
async function marginAsk(page: Page) {
  await selectEditorText(page, ANCHOR);
  await barAction(page, "Ask");
  const form = composer(page);
  const question = form.getByRole("textbox", { name: "Question" });
  await expect(question).toBeVisible();
  return {
    description: form.getByRole("textbox", { name: "Option 1 description" }),
    label: form.getByRole("textbox", { name: "Option 1 label" }),
    question,
    submit: form.getByRole("button", { exact: true, name: "Ask" }).last(),
  };
}

/** New thread's Message box, with the world's session chosen (`openBox`). */
async function newThreadBox(page: Page, world: BoxWorld) {
  const { field, scope } = await openBox(page, world, "message");
  return { field, send: scope.getByRole("button", { exact: true, name: CONTROL_LABELS.send }) };
}

/** The box at the foot of the reader's own message thread on the new issue page's Threads, which
 *  writes a reply in it (`MessageBox`). */
async function messageThreadFoot(page: Page, world: BoxWorld) {
  await withIssuePage(page.context(), "alice");
  await page.goto(threadsPath(world.host, world.message));
  await expect(openedRecord(page)).toHaveAttribute("data-thread-record", world.message);
  const box = recordBox(page, "foot");
  const field = box.getByRole("textbox", { exact: true, name: CONTROL_LABELS.reply });
  await expect(field).toBeVisible();
  return { field, send: box.getByRole("button", { exact: true, name: CONTROL_LABELS.send }) };
}

/** The ask's own turn in the Conversation, which draws the reply box of an answered ask. */
function askTurn(page: Page, world: BoxWorld): Locator {
  return page.locator(`[data-turn="ask:${world.ask}"]`);
}

/** Opens the reply box under the answered ask (`ask-thread-reply` in e2e/writing-drivers.ts). */
async function openAskReply(turn: Locator) {
  await turn.getByRole("button", { exact: true, name: "Write a reply" }).click();
  const field = turn.getByRole("textbox", { name: "Reply" });
  await expect(field).toBeVisible();
  return { field, send: turn.getByRole("button", { exact: true, name: "Reply" }) };
}

/** The Create issue dialog, opened on the world's project (`create-issue-spec` in
 *  e2e/writing-drivers.ts). */
async function createIssueDialog(page: Page) {
  await page.goto("/projects/CORE");
  await page
    .getByRole("complementary", { name: "Navigation" })
    .getByRole("button", { name: "New issue" })
    .click();
  const dialog = page.getByRole("dialog", { name: "Create issue" });
  const spec = dialog.getByRole("textbox", { name: "Spec (optional)" });
  await expect(spec).toBeVisible();
  return {
    create: dialog.getByRole("button", { exact: true, name: "Create" }),
    spec,
    title: dialog.getByRole("textbox", { exact: true, name: "Title" }),
  };
}

// SLOW(>=2s): Seeds the writing world, answers its ask from the Inbox card, and reads the answer.
test("S1: Answer stores an answer that opens with indented code as written", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "ask answer");
  await scope.getByRole("radio", { name: "Other" }).check();
  await pasteOver(field, CODE);
  const answered = answerTo(page, "POST", `/api/v1/asks/${world.ask}/answer`);
  await scope.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await answered).ok()).toBe(true);
  const { answer } = (await getAsk(world.ask, TREES)).ask;
  expectStored(answer?.text, answer?.text_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, sends from New thread on the issue page, and reads the
// stored message.
test("S2: Send stores a new thread's message that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, send } = await newThreadBox(page, world);
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/messages`);
  await send.click();
  const { message } = await getMessage(world.host, await createdId(posted), TREES);
  expectStored(message.body, message.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, replies at the foot of a message thread on the issue page,
// and reads the stored reply.
test("S3: Send stores a reply in an issue thread that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, send } = await messageThreadFoot(page, world);
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/messages`);
  await send.click();
  const { message } = await getMessage(world.host, await createdId(posted), TREES);
  expect(message.in_reply_to, "the thread the reply is in").toBe(world.message);
  expectStored(message.body, message.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, sends from the agent live view, and reads the stored message.
test("S4: Enter in the agent live view stores a message that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/agents/${SESSION.session_id}/messages`);
  await field.press("Enter");
  const message = await sessionMessage(await createdId(posted));
  expectStored(message?.body, message?.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, edits a comment in the spec's margin, and reads it back.
test("S5: Save stores a comment's edit that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, save } = await editAnchored(page, world);
  await pasteOver(field, CODE);
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  expect((await saved).ok()).toBe(true);
  const { comment } = await getComment(world.anchored, TREES);
  expectStored(comment.body, comment.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, asks from the spec's margin, and reads the stored ask.
test("S6: Ask stores a question that opens with indented code as written", async ({ page }) => {
  const world = await seedWritingBoxes();
  await openSpec(page, world.host, ANCHOR);
  const ask = await marginAsk(page);
  await pasteOver(ask.question, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/asks`);
  await ask.submit.click();
  const stored = (await getAsk(await createdId(posted), TREES)).ask;
  expectStored(stored.question, stored.question_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, asks with one option from the spec's margin, and reads the
// stored ask.
test("S7: Ask stores an option's description that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await openSpec(page, world.host, ANCHOR);
  const ask = await marginAsk(page);
  await ask.question.fill("Which way does the release go?");
  await ask.label.fill("Ship");
  await pasteOver(ask.description, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/asks`);
  await ask.submit.click();
  const stored = (await getAsk(await createdId(posted), TREES)).ask;
  expect(stored.options?.map((option) => option.label)).toEqual(["Ship"]);
  const option = stored.options?.[0];
  expectStored(option?.description, option?.description_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world and an answer, replies under the ask in the Conversation,
// reads the reply, and reloads the page to read the box again.
test("S8: Reply stores a reply in an ask's thread that opens with indented code as written, and empties its box", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await answerAsk(world.ask, { expected_edited_at: null, selected: ["Ship"] });
  await page.goto(`/issues/${world.host}/conversation`);
  const { field, send } = await openAskReply(askTurn(page, world));
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/comments`);
  await send.click();
  const { comment } = await getComment(await createdId(posted), TREES);
  expect(comment.ask_id, "the ask the reply is under").toBe(world.ask);
  expectStored(comment.body, comment.body_tree, CODE, CODE_TREE);
  await expect(field, "the Reply box after the send").toHaveValue("");
  // A reload while the page still holds the write asks to confirm leaving, which Playwright
  // answers by staying.
  await expect.poll(() => keptWrites(page)).toBe(0);
  await page.reload();
  const again = await openAskReply(askTurn(page, world));
  await expect(again.field, "the Reply box after a reload").toHaveValue("");
});

// SLOW(>=2s): Seeds the writing world, asks back with the Inbox card's split action, and reads the
// comment.
test("S9: Ask back stores a question back that opens with indented code as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "ask answer");
  await pasteOver(field, CODE);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/comments`);
  await sendAskBack(scope);
  const { comment } = await getComment(await createdId(posted), TREES);
  expect(comment.ask_id, "the ask the question back is on").toBe(world.ask);
  expectStored(comment.body, comment.body_tree, CODE, CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, creates an issue from the dialog, and reads its spec's text.
test("S10: Create stores a new issue's spec that opens with indented code as code", async ({
  page,
}) => {
  await seedWritingBoxes();
  const dialog = await createIssueDialog(page);
  await dialog.title.fill("Keep the code block");
  await pasteOver(dialog.spec, CODE);
  const posted = answerTo(page, "POST", "/api/v1/issues");
  await dialog.create.click();
  const created = await posted;
  expect(created.ok(), "the create").toBe(true);
  const issue = (await created.json()) as { readonly primary_artifact_id: string };
  await expect
    .poll(
      async () =>
        readingOf((await getArtifactText(issue.primary_artifact_id, TREES)).markdown_tree),
      { message: "the tree Dispatch serves the new spec as" }
    )
    .toEqual(CODE_TREE);
});

// SLOW(>=2s): Seeds the writing world, answers its ask from the Inbox card, and reads the answer.
test("S11: Answer stores an answer that is an indented list as written, its items side by side", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field, scope } = await openBox(page, world, "ask answer");
  await scope.getByRole("radio", { name: "Other" }).check();
  await pasteOver(field, LIST);
  const answered = answerTo(page, "POST", `/api/v1/asks/${world.ask}/answer`);
  await scope.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await answered).ok()).toBe(true);
  const { answer } = (await getAsk(world.ask, TREES)).ask;
  expectStored(answer?.text, answer?.text_tree, LIST, LIST_TREE);
});

// SLOW(>=2s): Seeds the writing world, edits a comment in the spec's margin, and reads its body
// and its blocks back. The edit also puts a new paragraph before the words and changes them. A
// save that carries no block ids has the server give the stored paragraph's id to the first
// paragraph of the new body, the new one (`itemblocks.Align`), so the words keep their id only
// through the id Save carries.
test("S12: Save stores indented code and a new paragraph put before a comment's changed words as written, and the words keep their block id", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const words = (await readCommentBody(world.anchored)).body;
  const blocks = async () => (await readCommentBody(world.anchored)).blocks ?? [];
  await expect
    .poll(async () => (await blocks()).map((block) => block.text), {
      message: "the comment's one block",
    })
    .toEqual([words]);
  const [kept] = await blocks();
  const { field, save } = await editAnchored(page, world);
  await expect(field).toHaveValue(words);
  await field.press("Control+Home");
  await pasteAtCaret(field, `${CODE}\nA new paragraph.\n\n`);
  await field.press("Control+End");
  await page.keyboard.type(" Then more.");
  const changed = `${words} Then more.`;
  const edited = `${CODE}\nA new paragraph.\n\n${changed}`;
  await expect(field).toHaveValue(edited);
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  expect((await saved).ok()).toBe(true);
  expect((await getComment(world.anchored, TREES)).comment.body).toBe(edited);
  await expect
    .poll(async () => (await blocks()).find((block) => block.text === changed)?.id, {
      message: "the id of the block that holds the comment's words",
    })
    .toBe(kept?.id);
});

// SLOW(>=2s): Seeds the writing world, sends from New thread on the issue page, and reads the
// stored message and its delivery.
test("C1: a thread message that opens with a space and /btw goes as a BTW", async ({ page }) => {
  const world = await seedWritingBoxes();
  const { field, send } = await newThreadBox(page, world);
  await pasteOver(field, BTW);
  const posted = answerTo(page, "POST", `/api/v1/issues/${world.host}/messages`);
  await send.click();
  const id = await createdId(posted);
  await expect
    .poll(async () => {
      const { message } = await getMessage(world.host, id, TREES);
      return {
        body: message.body,
        delivery: message.deliveries?.[0]?.delivery,
        target: message.target,
      };
    })
    .toEqual({ body: "x", delivery: "btw", target: `session:${SESSION.session_id}` });
});

for (const [id, body, command] of [
  ["C2", SLASH, "/compact"],
  ["C3", SHELL, "!ls"],
] as const) {
  // SLOW(>=2s): Seeds the writing world, sends from the agent live view, and reads the message.
  test(`${id}: the agent live view sends ${command} after a leading space as the command`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "agent live composer");
    await pasteOver(field, body);
    const posted = answerTo(page, "POST", `/api/v1/agents/${SESSION.session_id}/messages`);
    await field.press("Enter");
    expect((await sessionMessage(await createdId(posted)))?.body).toBe(command);
  });
}

// SLOW(>=2s): Seeds the writing world, opens a comment's edit, leaves the page, saves the comment
// from another session, and opens the edit again to save the kept edit.
test("K1: an edit kept with leading spaces over a comment saved since is offered, and Use my edit saves it as written", async ({
  page,
  playwright,
}) => {
  const world = await seedWritingBoxes();
  const written = "    new";
  const first = await editAnchored(page, world);
  await pasteOver(first.field, written);
  await page.goto("/");

  // The comment's author saves through a separate API request context, not through the page.
  const otherSession = await playwright.request.newContext({
    baseURL: baseUrl,
    extraHTTPHeaders: await userHeaders("alice"),
  });
  try {
    const changed = await otherSession.patch(`/api/v1/comments/${world.anchored}`, {
      data: { body: "new" },
    });
    expect(changed.ok()).toBe(true);
  } finally {
    await otherSession.dispose();
  }

  const { card, field, save } = await editAnchored(page, world);
  await expect(
    card.getByRole("status").filter({ hasText: "This comment changed since you wrote your edit." })
  ).toContainText("new");
  await expect(field).toHaveValue("new");
  await expect(field).not.toBeEditable();
  await card.getByRole("button", { name: "Use my edit" }).click();
  await expect(field).toHaveValue(written);
  await expect(field).toBeEditable();
  const saved = answerTo(page, "PUT", commentBodyPath(world.anchored));
  await save.click();
  expect((await saved).ok()).toBe(true);
  expect((await getComment(world.anchored, TREES)).comment.body).toBe(written);
});

// SLOW(>=2s): Seeds the writing world and a second ask, and answers both from their Inbox cards.
test("W1: an answer with an option picked carries no text for whitespace alone, and carries a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const second = await createAsk(
    world.host,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way does it go next?" },
    AGENT
  );
  const blankPath = `/api/v1/asks/${world.ask}/answer`;
  const blank = watchWrites(page, "POST", blankPath);
  const { field, scope } = await openBox(page, world, "ask answer");
  await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
  await pasteOver(field, BLANK);
  const blankLanded = answerTo(page, "POST", blankPath);
  await scope.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await blankLanded).ok()).toBe(true);
  expect(blank).toHaveLength(1);
  expect(blank[0]?.input).toHaveProperty("selected", ["Ship"]);
  expect(blank[0]?.input).not.toHaveProperty("text");

  const wordPath = `/api/v1/asks/${second.id}/answer`;
  const word = watchWrites(page, "POST", wordPath);
  const card = await askCard(page, second.id);
  await card.getByRole("radio", { exact: true, name: "Ship" }).check();
  await pasteOver(card.locator("[data-ask-answer]"), "word");
  const wordLanded = answerTo(page, "POST", wordPath);
  await card.getByRole("button", { exact: true, name: "Answer" }).click();
  expect((await wordLanded).ok()).toBe(true);
  expect(word).toHaveLength(1);
  expect(word[0]?.input).toHaveProperty("selected", ["Ship"]);
  expect(word[0]?.input).toHaveProperty("text", "word");
});

for (const [id, where] of [
  ["W2", "a new thread's Message box"],
  ["W3", "a reply in an issue thread"],
] as const) {
  // SLOW(>=2s): Seeds the writing world, opens a message box on the issue page, and presses Send.
  test(`${id}: ${where} sends nothing for whitespace alone, and sends a word as written`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const path = `/api/v1/issues/${world.host}/messages`;
    const sent = watchWrites(page, "POST", path);
    const { field, send } =
      id === "W2" ? await newThreadBox(page, world) : await messageThreadFoot(page, world);
    await pasteOver(field, BLANK);
    await expect(send).toBeDisabled();
    await field.press("ControlOrMeta+Enter");
    await pastAnySend(page);
    expect(sent, "what whitespace alone sent").toEqual([]);

    await pasteOver(field, "word");
    const landed = answerTo(page, "POST", path);
    await send.click();
    expect((await landed).ok()).toBe(true);
    expect(sent).toHaveLength(1);
    expect(sent[0]?.input).toHaveProperty("body", "word");
  });
}

// SLOW(>=2s): Seeds the writing world, and presses Enter in the agent live view twice.
test("W4: the agent live view sends nothing for whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/agents/${SESSION.session_id}/messages`;
  const sent = watchWrites(page, "POST", path);
  const { field } = await openBox(page, world, "agent live composer");
  await pasteOver(field, BLANK);
  await field.press("Enter");
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "POST", path);
  await field.press("Enter");
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, edits a comment in the spec's margin, and presses Save.
test("W5: Save sends no comment edit of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = commentBodyPath(world.anchored);
  const writes = watchWritesUnder(page, [
    `/api/v1/comments/${world.anchored}`,
    `/api/v2/comments/${world.anchored}`,
  ]);
  const saves = watchWrites(page, "PUT", path);
  const { field, save } = await editAnchored(page, world);
  await pasteOver(field, BLANK);
  await pressRefused(save);
  await pastAnySend(page);
  expect(writes, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "PUT", path);
  await save.click();
  expect((await landed).ok()).toBe(true);
  expect(writes.map((write) => write.path)).toEqual([path]);
  expect(saves[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, opens an ask in the spec's margin, and presses Ask.
test("W6: Ask sends no question of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/issues/${world.host}/asks`;
  const sent = watchWrites(page, "POST", path);
  await openSpec(page, world.host, ANCHOR);
  const ask = await marginAsk(page);
  await pasteOver(ask.question, BLANK);
  await pressRefused(ask.submit);
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(ask.question, "word");
  const landed = answerTo(page, "POST", path);
  await ask.submit.click();
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("question", "word");
});

// SLOW(>=2s): Seeds the writing world, and sends two asks with one option from the spec's margin.
test("W7: Ask sends no option description of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/issues/${world.host}/asks`;
  const sent = watchWrites(page, "POST", path);
  await openSpec(page, world.host, ANCHOR);
  const first = await marginAsk(page);
  await first.question.fill("Which way does the release go?");
  await first.label.fill("Ship");
  await pasteOver(first.description, BLANK);
  const blankLanded = answerTo(page, "POST", path);
  await first.submit.click();
  expect((await blankLanded).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("options", [{ label: "Ship" }]);

  // A send closes the margin's compose once it lands, and the selection bar opens no new compose
  // while one is still out.
  await expect(first.question).toBeHidden();
  const second = await marginAsk(page);
  await second.question.fill("Which way does the next release go?");
  await second.label.fill("Ship");
  await pasteOver(second.description, "word");
  const wordLanded = answerTo(page, "POST", path);
  await second.submit.click();
  expect((await wordLanded).ok()).toBe(true);
  expect(sent).toHaveLength(2);
  expect(sent[1]?.input).toHaveProperty("options", [{ description: "word", label: "Ship" }]);
});

// SLOW(>=2s): Seeds the writing world and an answer, and presses Reply under the ask in the
// Conversation.
test("W8: Reply sends no reply in an ask's thread of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await answerAsk(world.ask, { expected_edited_at: null, selected: ["Ship"] });
  const path = `/api/v1/issues/${world.host}/comments`;
  const sent = watchWrites(page, "POST", path);
  await page.goto(`/issues/${world.host}/conversation`);
  const { field, send } = await openAskReply(askTurn(page, world));
  await pasteOver(field, BLANK);
  await pressRefused(send);
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "POST", path);
  await send.click();
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("ask_id", world.ask);
  expect(sent[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, and presses the Inbox card's split action, Ask back.
test("W9: Ask back sends no question back of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const path = `/api/v1/issues/${world.host}/comments`;
  const sent = watchWrites(page, "POST", path);
  const { field, scope } = await openBox(page, world, "ask answer");
  await pasteOver(field, BLANK);
  // With no option picked, the split button's own action is Ask back.
  const askBack = scope.locator("[data-ask-action]");
  await expect(askBack).toHaveText("Ask back");
  await pressRefused(askBack);
  await pastAnySend(page);
  expect(sent, "what whitespace alone sent").toEqual([]);

  await pasteOver(field, "word");
  const landed = answerTo(page, "POST", path);
  await sendAskBack(scope);
  expect((await landed).ok()).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("ask_id", world.ask);
  expect(sent[0]?.input).toHaveProperty("body", "word");
});

// SLOW(>=2s): Seeds the writing world, and creates two issues from two Create dialogs.
test("W10: Create sends no spec of whitespace alone, and sends a word as written", async ({
  page,
}) => {
  await seedWritingBoxes();
  const path = "/api/v1/issues";
  const sent = watchWrites(page, "POST", path);
  const first = await createIssueDialog(page);
  await first.title.fill("Rotate the backup keys");
  await pasteOver(first.spec, BLANK);
  const blankLanded = answerTo(page, "POST", path);
  await first.create.click();
  const created = await blankLanded;
  expect(created.ok(), "the first create").toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]?.input).toHaveProperty("title", "Rotate the backup keys");
  expect(sent[0]?.input).not.toHaveProperty("spec");

  // The dialog opens the new issue once the create lands; leaving while the page still holds the
  // write asks to confirm, which Playwright answers by staying.
  const { key } = (await created.json()) as { readonly key: string };
  await expect(page).toHaveURL(new RegExp(`/issues/${key}(?:[/?#]|$)`));
  await expect.poll(() => keptWrites(page)).toBe(0);
  const second = await createIssueDialog(page);
  await second.title.fill("Paint the lobby walls");
  await pasteOver(second.spec, "word");
  const wordLanded = answerTo(page, "POST", path);
  await second.create.click();
  expect((await wordLanded).ok(), "the second create").toBe(true);
  expect(sent).toHaveLength(2);
  expect(sent[1]?.input).toHaveProperty("spec", "word");
});
