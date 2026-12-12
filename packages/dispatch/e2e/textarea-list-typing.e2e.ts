/** @stack real
 * Dispatch stores the actual Markdown the document editor writes, while a real browser preserves
 * native insertText undo and focus. These rows put words on a line of two markers by keys,
 * inserted text, an input method, a paste and a drop, with blanks before them and more under the
 * line, and press Shift+Tab on an indented one, beside the document editor. */
import { gfmItems } from "../web/src/__tests__/markdown-list-items";
import { createComment, createIssue, getArtifactText } from "./api";
import { documentEditor, openSpec, placeCaretIn } from "./editor";
import { wordsInField } from "./issue-page-l";
import { selectionInEditor } from "./list-items";
import { expect, test } from "./test";
import { caret, expectCaret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

// Words typed at the start of the outer item's words on a line of two markers, right before the
// inner marker, go on the outer item's own line, and the inner marker moves to a line of its own
// at the outer item's content column, as the document editor's outer item holds an empty
// paragraph before its sublist. The literal start of that line stands at the start of the outer
// item's words, as the editor has no place before them: words typed there go in at that start
// and the line keeps its outer marker. One character typed there, or a whole word inserted as one
// input, goes in with the new line and indent as one native insertText. The caret ends after
// those words, and one undo restores the text before that input. The box keeps the focus.
for (const typing of ["pressSequentially", "insertText"] as const) {
  // SLOW(>=2s): Opens a real comment, types at the start of a line of two markers and before its inner marker, and undoes each typing.
  test(`comment: words typed at the start of a line of two markers or before its inner marker go on the outer item's line: ${typing}`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    const before = "- Alpha\n- - Bravo";
    await field.fill(before);
    await expect(field).toHaveValue(before);
    expect(gfmItems(before)).toEqual([
      ["Alpha", null, 1, null],
      ["", null, 1, null],
      ["Bravo", "", 2, null],
    ]);
    const word = typing === "pressSequentially" ? "Z" : "Zed";
    const typed = `- Alpha\n- ${word}\n  - Bravo`;
    expect(gfmItems(typed)).toEqual([
      ["Alpha", null, 1, null],
      [word, null, 1, null],
      ["Bravo", word, 2, null],
    ]);
    for (const at of ["- Alpha\n".length, "- Alpha\n- ".length]) {
      await caret(field, at);
      await expectCaret(field, at);
      if (typing === "pressSequentially") await field.pressSequentially(word);
      else await page.keyboard.insertText(word);
      await expect(field).toHaveValue(typed);
      await expectCaret(field, `- Alpha\n- ${word}`.length);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(before);
      await expect(field).toBeFocused();
    }
  });
}

// SLOW(>=2s): Opens a real comment and composes a word with an input method at the start of a
// line of two markers and before its inner marker. Words an input method composes are typed words
// too, so they go on the outer item's line as the words typed above do, and the inner item stays
// under them: `- Zed- Bravo` reads as one item.
test("comment: words an input method composes at the start of a line of two markers or before its inner marker go on the outer item's line", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "comment");
  const before = "- Alpha\n- - Bravo";
  const typed = "- Alpha\n- Zed\n  - Bravo";
  const cdp = await page.context().newCDPSession(page);
  for (const at of ["- Alpha\n".length, "- Alpha\n- ".length]) {
    await field.fill(before);
    await caret(field, at);
    await cdp.send("Input.imeSetComposition", { selectionEnd: 3, selectionStart: 3, text: "Zed" });
    await cdp.send("Input.insertText", { text: "Zed" });
    await expect(field).toHaveValue(typed);
    expect(gfmItems(await field.inputValue())).toEqual([
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
    ]);
    await expect(field).toBeFocused();
  }
});

/** The line of two markers the rows below put words into: the text before, the places they put
 *  them, at the line's start and before the inner marker, the text `Zed` gives, and the items GFM
 *  reads in it, Bravo under the outer item Zed. */
const TWO_MARKERS = {
  before: "- Alpha\n- - Bravo",
  items: [
    ["Alpha", null, 1, null],
    ["Zed", null, 1, null],
    ["Bravo", "Zed", 2, null],
  ],
  places: ["- Alpha\n".length, "- Alpha\n- ".length],
  typed: "- Alpha\n- Zed\n  - Bravo",
} as const;

// SLOW(>=2s): Opens a real comment and pastes a word from the clipboard with the paste key at the
// start of a line of two markers and before its inner marker. Pasted words are words put in at the
// caret too, so they go on the outer item's line as typed words do, as one native insertText: the
// caret ends after them, and one undo restores the text before the paste.
test("comment: words pasted at the start of a line of two markers or before its inner marker go on the outer item's line", async ({
  context,
  page,
}) => {
  const { before, items, places, typed } = TWO_MARKERS;
  expect(gfmItems(typed)).toEqual(items);
  const world = await seedWritingBoxes();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const { field } = await openBox(page, world, "comment");
  await page.evaluate(() => navigator.clipboard.writeText("Zed"));
  for (const at of places) {
    await field.fill(before);
    await caret(field, at);
    await field.press("ControlOrMeta+V");
    await expect(field).toHaveValue(typed);
    await expectCaret(field, "- Alpha\n- Zed".length);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
    await expect(field).toBeFocused();
  }
});

// SLOW(>=2s): Opens a real spec and a real comment and pastes ` Zed`, words that start with a blank,
// into the outer item of a line of two markers: in the editor into the item's empty paragraph
// above Bravo, in the box at the line's start and before the inner marker. The editor keeps Bravo
// under the outer item, as words typed there key by key do in the box; the box keeps the same
// items, depths and words, and the focus.
test("comment: words pasted with a blank before them on a line of two markers keep the inner item, as the editor does", async ({
  context,
  page,
}) => {
  const { before } = TWO_MARKERS;
  const world = await seedWritingBoxes();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const issue = await createIssue({ project: "CORE", spec: `${before}\n`, title: "Paste a blank" });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Bravo");
  const editor = documentEditor(page);
  await placeCaretIn(editor, "before", "Bravo");
  await page.keyboard.press("ArrowUp");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
  await page.evaluate(() => navigator.clipboard.writeText(" Zed"));
  const unpasted = gfmItems(await stored());
  await page.keyboard.press("ControlOrMeta+V");
  let editorItems = unpasted;
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems;
    })
    .not.toEqual(unpasted);
  expect(editorItems).toEqual([
    ["Alpha", null, 1, null],
    ["Zed", null, 1, null],
    ["Bravo", "Zed", 2, null],
  ]);

  const { field } = await openBox(page, world, "comment");
  await page.evaluate(() => navigator.clipboard.writeText(" Zed"));
  for (const at of TWO_MARKERS.places) {
    await field.fill(before);
    await caret(field, at);
    await field.press("ControlOrMeta+V");
    expect(gfmItems(await field.inputValue())).toEqual(editorItems);
    await expect(field).toBeFocused();
  }
});

// SLOW(>=2s): Opens a real comment and puts ` Zed`, words that start with a blank, at the start of a
// line of two markers and before its inner marker: typed key by key, as one inserted text, and
// written with an input method (Chrome DevTools, so Chromium only). Each way keeps Bravo under the
// outer item Zed, as the row above reads the editor's paste, and the focus stays in the box.
for (const way of ["pressSequentially", "insertText", "composition"] as const) {
  test(`comment: words with a blank before them on a line of two markers keep the inner item: ${way}`, async ({
    page,
  }) => {
    const { before, items, places } = TWO_MARKERS;
    const words = " Zed";
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "comment");
    const cdp = way === "composition" ? await page.context().newCDPSession(page) : undefined;
    for (const at of places) {
      await field.fill(before);
      await caret(field, at);
      if (way === "pressSequentially") await field.pressSequentially(words);
      else if (way === "insertText") await page.keyboard.insertText(words);
      else {
        await cdp?.send("Input.imeSetComposition", {
          selectionEnd: words.length,
          selectionStart: words.length,
          text: words,
        });
        await cdp?.send("Input.insertText", { text: words });
      }
      expect(gfmItems(await field.inputValue())).toEqual(items);
      await expect(field).toBeFocused();
    }
  });
}

// SLOW(>=2s): Opens a real spec and a real comment where the line of two markers has more under
// it: Kid, a sublist of the inner item Bravo, or Second, an item after Bravo in the outer item's
// sublist. It pastes ` Zed`, words that start with a blank, into the editor's outer item, in its
// empty paragraph above Bravo, and puts the same words into the box at the line's start and
// before the inner marker, typed key by key and pasted. The editor keeps Kid under Bravo and
// Second beside Bravo under Zed; the box keeps the same items, depths and words, and the focus.
for (const [before, items] of [
  [
    "- Alpha\n- - Bravo\n    - Kid",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Kid", "Bravo", 3, null],
    ],
  ],
  [
    "- Alpha\n- - Bravo\n  - Second",
    [
      ["Alpha", null, 1, null],
      ["Zed", null, 1, null],
      ["Bravo", "Zed", 2, null],
      ["Second", "Zed", 2, null],
    ],
  ],
] as const) {
  test(`comment: words with a blank before them on a line of two markers keep what is under it, as the editor does: ${JSON.stringify(before)}`, async ({
    context,
    page,
  }) => {
    const words = " Zed";
    const world = await seedWritingBoxes();
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const issue = await createIssue({
      project: "CORE",
      spec: `${before}\n`,
      title: "A blank before a sublist",
    });
    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Bravo");
    const editor = documentEditor(page);
    await placeCaretIn(editor, "before", "Bravo");
    await page.keyboard.press("ArrowUp");
    expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
    await page.evaluate((text) => navigator.clipboard.writeText(text), words);
    const unpasted = gfmItems(await stored());
    await page.keyboard.press("ControlOrMeta+V");
    let editorItems = unpasted;
    await expect
      .poll(async () => {
        editorItems = gfmItems(await stored());
        return editorItems;
      })
      .not.toEqual(unpasted);
    expect(editorItems).toEqual(items);

    const { field } = await openBox(page, world, "comment");
    await page.evaluate((text) => navigator.clipboard.writeText(text), words);
    for (const way of ["typed", "pasted"] as const) {
      for (const at of TWO_MARKERS.places) {
        await field.fill(before);
        await caret(field, at);
        if (way === "typed") await field.pressSequentially(words);
        else await field.press("ControlOrMeta+V");
        expect(gfmItems(await field.inputValue()), `${way} at ${at}`).toEqual(editorItems);
        await expect(field).toBeFocused();
      }
    }
  });
}

// SLOW(>=2s): Opens a real spec and a real comment holding a line of two markers indented under
// Alpha, and presses Shift+Tab with the caret at the start of Bravo's words, the inner item, in
// each one. The editor lifts Bravo beside the emptied outer item under Alpha and writes a blank
// before it; the box keeps no blank, under difference (2). Typing words into that emptied item
// makes their Markdown readings agree. The comment keeps the focus, and one undo takes back
// the lift before its typed reading is compared with the editor's.
test("comment: Shift+Tab on the inner item of an indented line of two markers keeps the items, as the editor does", async ({
  page,
}) => {
  const before = "- Alpha\n  - - Bravo\n  - Charlie\n- Delta";
  const world = await seedWritingBoxes();
  const issue = await createIssue({
    project: "CORE",
    spec: `${before}\n`,
    title: "Lift the inner item of two markers",
  });
  const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  await openSpec(page, issue.key, "Delta");
  const editor = documentEditor(page);
  await placeCaretIn(editor, "before", "Bravo");
  const unmoved = gfmItems(await stored());
  await page.keyboard.press("Shift+Tab");
  let editorItems = unmoved;
  await expect
    .poll(async () => {
      editorItems = gfmItems(await stored());
      return editorItems;
    })
    .not.toEqual(unmoved);
  expect(editorItems).toEqual([
    ["Alpha", null, 1, null],
    ["", "Alpha", 2, null],
    ["Bravo", "Alpha", 2, null],
    ["Charlie", "Alpha", 2, null],
    ["Delta", null, 1, null],
  ]);
  await placeCaretIn(editor, "before", "Bravo");
  await page.keyboard.press("ArrowUp");
  expect(await selectionInEditor(editor)).toEqual({ anchor: ["", 0], focus: ["", 0] });
  await page.keyboard.insertText("Zed");
  let typedItems = editorItems;
  await expect
    .poll(async () => {
      typedItems = gfmItems(await stored());
      return typedItems;
    })
    .not.toEqual(editorItems);
  expect(typedItems).toEqual([
    ["Alpha", null, 1, null],
    ["Zed", "Alpha", 2, null],
    ["Bravo", "Alpha", 2, null],
    ["Charlie", "Alpha", 2, null],
    ["Delta", null, 1, null],
  ]);

  const { field } = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, before.indexOf("Bravo"));
  await field.press("Shift+Tab");
  const after = "- Alpha\n  -\n  - Bravo\n  - Charlie\n- Delta";
  await expect(field).toHaveValue(after);
  await expect(field).toBeFocused();
  await field.press("ControlOrMeta+z");
  await expect(field).toHaveValue(before);

  await caret(field, before.indexOf("Bravo"));
  await field.press("Shift+Tab");
  await expect(field).toHaveValue(after);
  // The retained outer marker is bare; its separator is Markdown syntax, not the editor's words.
  const emptyEnd = "- Alpha\n  -".length;
  await caret(field, emptyEnd);
  await page.keyboard.insertText(" Zed");
  await expect(field).toHaveValue(`${after.slice(0, emptyEnd)} Zed${after.slice(emptyEnd)}`);
  expect(gfmItems(await field.inputValue())).toEqual(typedItems);
  await expect(field).toBeFocused();
});

// SLOW(>=2s): Opens a real comment and drags the word of a comment on the page, selected, with the
// mouse to the start of a line of two markers and to the place before its inner marker. Dropped
// words are words put in at the caret too, so they go on the outer item's line as typed words do.
// The box reads them once the browser has dropped them, so the browser's drop is one undo step
// and the box's change a second: the first undo gives the browser's own dropped text, and the
// next the text before the drop. The word is dragged out of text no one can edit, so the drop
// copies it and leaves the comment as it was.
test("comment: words dropped at the start of a line of two markers or before its inner marker go on the outer item's line", async ({
  page,
}) => {
  const { before, items, places, typed } = TWO_MARKERS;
  expect(gfmItems(typed)).toEqual(items);
  const world = await seedWritingBoxes();
  await createComment(world.host, { body: "Zed" });
  const { field } = await openBox(page, world, "comment");
  const word = page.getByRole("list", { name: "Conversation turns" }).getByText("Zed", {
    exact: true,
  });
  await expect(word).toHaveCount(1);
  for (const at of places) {
    await field.fill(before);
    await field.scrollIntoViewIfNeeded();
    await expect(word).toBeInViewport();
    // The place `at` of the box's text on the screen, from the box's own padding, border, line
    // height and scroll, and the width of the text before it on its line in the box's font: half
    // a line down that line, and one pixel past that width, inside the next character's first
    // half, so the drop lands at `at`.
    const { width } = await wordsInField(
      field,
      before.slice(before.lastIndexOf("\n", at - 1) + 1, at)
    );
    const text = await field.evaluate((element) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      const style = getComputedStyle(element);
      const box = element.getBoundingClientRect();
      const lineHeight =
        style.lineHeight === "normal"
          ? Number.parseFloat(style.fontSize) * 1.2
          : Number.parseFloat(style.lineHeight);
      const left = box.left + element.clientLeft + Number.parseFloat(style.paddingLeft);
      const top = box.top + element.clientTop + Number.parseFloat(style.paddingTop);
      return { left: left - element.scrollLeft, lineHeight, top: top - element.scrollTop };
    });
    const lines = before.slice(0, at).split("\n").length;
    const place = { x: text.left + width + 1, y: text.top + text.lineHeight * (lines - 0.5) };
    await word.selectText();
    const from = await word.evaluate((element) => {
      const box = element.getBoundingClientRect();
      return { x: box.left + box.width / 2, y: box.top + box.height / 2 };
    });
    await page.mouse.move(from.x, from.y);
    await page.mouse.down();
    await page.mouse.move(place.x, place.y, { steps: 5 });
    await page.mouse.up();
    await expect(field).toHaveValue(typed);
    await expect(word).toHaveText("Zed");
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(`${before.slice(0, at)}Zed${before.slice(at)}`);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(before);
  }
});
