/** @stack real
 * Dispatch serves each writing box, and a real browser takes each list key and each way words go
 * in. Each row is one cell of the grid of the list actions by their input paths in each of the
 * nine boxes, titled `grid: <box>: <action> by <path>`. Each row reads the box's text, its caret
 * or selection and its focus after the action; each Undo row reads that one Undo gives back the
 * text, the caret or the selection with its direction, and the focus from before the action.
 *
 * The cells with no row, and why:
 * - The newline key, Tab and Shift-Tab by inserted text, a paste or a drop: a line break or a tab
 *   that comes in as text is words, which the rows of words put in judge.
 * - The newline key by a `beforeinput` of `insertLineBreak` or `insertParagraph` with no keydown:
 *   the box's newline key is a key, and the browser makes such an input's edit itself.
 * - The newline key over a selection, by any path: the list keys leave that key to the browser,
 *   which makes its own edit, with no delete before a split.
 * - A composition over a selection: a composition replaces the selection.
 * - Words after Tab or Shift-Tab over a selection: the key leaves the selection, and words put in
 *   replace it, which is the browser's own edit and no list key's.
 */

import { type CDPSession, expect, type Locator, type Page, test } from "./textarea-list-test";
import {
  type Box,
  boxes,
  caret,
  composeText,
  dragOnto,
  expectCaret,
  expectSelected,
  openBox,
  select,
  sendsOnEnter,
} from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const WORDS = "Zed";
const TWO_MARKERS = "- Alpha\n- - Bravo";
const LINE_START = "- Alpha\n".length;
const TYPED = "- Alpha\n- Zed\n  - Bravo";
const FLAT = "- One\n- Two\n- Three";
const NESTED = "- One\n  - Two\n  - Three";

/** DevTools' modifier bit for Shift. */
const SHIFT = 8;

/** Each key cell: the key, the text and caret it starts from, and the text and caret it leaves. */
function keyCells(box: Box) {
  return [
    {
      action: "newline key",
      after: "- One\n- ",
      at: "- One".length,
      before: "- One",
      key: sendsOnEnter(box) ? "Shift+Enter" : "Enter",
      to: "- One\n- ".length,
    },
    {
      action: "Tab",
      after: "- One\n  - Two",
      at: "- One\n- Two".length,
      before: "- One\n- Two",
      key: "Tab",
      to: "- One\n  - Two".length,
    },
    {
      action: "Shift-Tab",
      after: "- One\n- Two",
      at: "- One\n  - Two".length,
      before: "- One\n  - Two",
      key: "Shift+Tab",
      to: "- One\n- Two".length,
    },
  ] as const;
}

const SELECTION_CELLS = [
  { action: "Tab over a selection of two items", after: NESTED, before: FLAT, key: "Tab" },
  { action: "Shift-Tab over a selection", after: FLAT, before: NESTED, key: "Shift+Tab" },
] as const;

/** From Two's words to the end of `text`, which holds the two items Two and Three. */
function twoItems(text: string): [number, number] {
  return [text.indexOf("Two"), text.length];
}

/** Opens `box` with `text` in it. */
async function openWith(page: Page, box: Box, text: string): Promise<Locator> {
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, box);
  await field.fill(text);
  return field;
}

/** Presses `key` as an input method takes it while its composition is open: its keydown and keyup
 *  carry keyCode 229, to which Chromium gives no default action. */
async function pressAsInputMethod(cdp: CDPSession, key: string): Promise<void> {
  const name = key.replace("Shift+", "");
  const event = {
    code: name,
    key: name,
    modifiers: key.startsWith("Shift+") ? SHIFT : 0,
    windowsVirtualKeyCode: 229,
  };
  await cdp.send("Input.dispatchKeyEvent", { ...event, type: "rawKeyDown" });
  await cdp.send("Input.dispatchKeyEvent", { ...event, type: "keyUp" });
}

/** WORDS in an element `tag` marked `mark`, at the top left of the screen and inside the box's
 *  open dialog, which a press outside it closes. */
async function plant(field: Locator, tag: "span" | "textarea", mark: string): Promise<Locator> {
  await field.evaluate(
    (box, [words, name, attribute]) => {
      const element = document.createElement(name);
      element.setAttribute(attribute, "");
      if (element instanceof HTMLTextAreaElement) element.value = words;
      else element.textContent = words;
      element.style.cssText =
        "position:fixed;top:8px;left:8px;z-index:2147483647;background:white;color:black;font:16px sans-serif";
      (box.closest('[role="dialog"]') ?? document.body).append(element);
    },
    [WORDS, tag, mark] as const
  );
  return field.page().locator(`[${mark}]`);
}

/** Puts WORDS in at `at` of the box's text by `path`. */
async function putWords(page: Page, field: Locator, path: string, at: number): Promise<void> {
  if (path === "a drag of selected text") {
    // Text no one can edit, so the drop copies it.
    await dragOnto(field, await plant(field, "span", "data-planted-words"), at);
    return;
  }
  if (path === "a clipboard paste") {
    // Firefox grants no clipboard permission, so the copy key fills the clipboard, not a script.
    const copy = await plant(field, "textarea", "data-copied-words");
    await copy.selectText();
    await copy.press("ControlOrMeta+c");
    await copy.evaluate((element) => element.remove());
  }
  await caret(field, at);
  if (path === "keys one by one") await field.pressSequentially(WORDS);
  else if (path === "one inserted text") await page.keyboard.insertText(WORDS);
  else if (path === "a clipboard paste") await field.press("ControlOrMeta+V");
  else await composeText(page, WORDS);
}

/** Each way words go in at a caret, as `putWords` names them. */
const WORD_PATHS = [
  "keys one by one",
  "one inserted text",
  "a clipboard paste",
  "a composition",
  "a drag of selected text",
] as const;

for (const box of [...boxes, "issue page composer"] as const) {
  for (const { action, after, at, before, key, to } of keyCells(box)) {
    // SLOW(>=2s): Seeds the writing world and opens the real box before the key.
    test(`grid: ${box}: ${action} by keydown`, async ({ page }) => {
      const field = await openWith(page, box, before);
      await caret(field, at);
      await field.press(key);
      await expect(field).toHaveValue(after);
      await expectCaret(field, to);
    });

    // SLOW(>=2s): Seeds the writing world and opens the real box before the key and its Undo.
    test(`grid: ${box}: ${action} by keydown then Undo`, async ({ page }) => {
      const field = await openWith(page, box, before);
      await caret(field, at);
      await field.press(key);
      await expect(field).toHaveValue(after);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(before);
      await expectCaret(field, at);
    });

    // SLOW(>=2s): Seeds the writing world and opens the real box before the composition. The key
    // is the input method's, so the box holds what the input method commits, at the caret.
    test(`grid: ${box}: ${action} by keydown with a composition open`, async ({ page }) => {
      const field = await openWith(page, box, before);
      await caret(field, at);
      await composeText(page, WORDS, (cdp) => pressAsInputMethod(cdp, key));
      await expect(field).toHaveValue(`${before.slice(0, at)}${WORDS}${before.slice(at)}`);
      await expectCaret(field, at + WORDS.length);
    });

    // Words go in where the key left the caret, by each path, as the person types on: the box's
    // text then holds them there, with the caret after them.
    for (const path of WORD_PATHS) {
      // SLOW(>=2s): Seeds the writing world and opens the real box before the key and the words.
      test(`grid: ${box}: words after ${action} by ${path}`, async ({ page }) => {
        const field = await openWith(page, box, before);
        await caret(field, at);
        await field.press(key);
        await expect(field).toHaveValue(after);
        await putWords(page, field, path, to);
        await expect(field).toHaveValue(`${after.slice(0, to)}${WORDS}${after.slice(to)}`);
        await expectCaret(field, to + WORDS.length);
      });
    }

    // SLOW(>=2s): Seeds the writing world and opens the real box before the key, the typed key and
    // its Undo. One Undo takes back the typed key alone, and the caret stands where the list key
    // left it.
    test(`grid: ${box}: words after ${action} by a key then Undo`, async ({ page }) => {
      const field = await openWith(page, box, before);
      await caret(field, at);
      await field.press(key);
      await field.pressSequentially("Z");
      await expect(field).toHaveValue(`${after.slice(0, to)}Z${after.slice(to)}`);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(after);
      await expectCaret(field, to);
    });
  }

  for (const { action, after, before, key } of SELECTION_CELLS) {
    // SLOW(>=2s): Seeds the writing world and opens the real box before the key.
    test(`grid: ${box}: ${action} by keydown`, async ({ page }) => {
      const field = await openWith(page, box, before);
      await select(field, ...twoItems(before), "backward");
      await field.press(key);
      await expect(field).toHaveValue(after);
      await expectSelected(field, ...twoItems(after), "backward");
    });

    // SLOW(>=2s): Seeds the writing world and opens the real box before the key and its Undo.
    test(`grid: ${box}: ${action} by keydown then Undo`, async ({ page }) => {
      const field = await openWith(page, box, before);
      await select(field, ...twoItems(before), "backward");
      await field.press(key);
      await expect(field).toHaveValue(after);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(before);
      await expectSelected(field, ...twoItems(before), "backward");
    });

    // Words typed over the selection the key left are the browser's own edit, as at `main`: they
    // replace the selected text, and the list keys take no part.
    if (box === "comment") {
      // SLOW(>=2s): Seeds the writing world and opens the real box before the key and the words.
      test(`grid: ${box}: words typed over the selection ${action} left`, async ({ page }) => {
        const field = await openWith(page, box, before);
        await select(field, ...twoItems(before), "backward");
        await field.press(key);
        const [start, end] = twoItems(after);
        await field.pressSequentially(WORDS);
        await expect(field).toHaveValue(`${after.slice(0, start)}${WORDS}${after.slice(end)}`);
        await expectCaret(field, start + WORDS.length);
      });
    }
  }

  // `@firefox @webkit`: each engine puts typed keys, a paste and a drop into a box its own way:
  // which of them fire a `beforeinput` the box can cancel, and where the caret stands at a drop's.
  // A composition goes through Chrome DevTools, and inserted text stays the engines' own rows.
  for (const [path, tags] of [
    ["keys one by one", " @firefox @webkit"],
    ["one inserted text", ""],
    ["a clipboard paste", " @firefox @webkit"],
    ["a composition", ""],
    ["a drag of selected text", " @firefox @webkit"],
  ] as const) {
    // SLOW(>=2s): Seeds the writing world and opens the real box before the words go in.
    test(`grid: ${box}: words at the start of a line of two markers by ${path}${tags}`, async ({
      page,
    }) => {
      const field = await openWith(page, box, TWO_MARKERS);
      await putWords(page, field, path, LINE_START);
      await expect(field).toHaveValue(TYPED);
      await expectCaret(field, "- Alpha\n- Zed".length);
    });
  }

  // SLOW(>=2s): Seeds the writing world and opens the real box before the key and its Undo. One
  // key is one input: each key typed is an undo step of its own.
  test(`grid: ${box}: words at the start of a line of two markers by a key then Undo @firefox @webkit`, async ({
    page,
  }) => {
    const field = await openWith(page, box, TWO_MARKERS);
    await caret(field, LINE_START);
    await field.pressSequentially("Z");
    await expect(field).toHaveValue("- Alpha\n- Z\n  - Bravo");
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(TWO_MARKERS);
    await expectCaret(field, LINE_START);
  });
}

// SLOW(>=2s): Seeds the writing world and opens the real comment box. This row fails by design:
// the planted listener's throw is a page error, which fails the row.
test("grid control: a listener that throws fails the row", async ({ page }) => {
  const field = await openWith(page, "comment", "");
  await field.evaluate((element) =>
    element.addEventListener("beforeinput", () => {
      throw new Error("a beforeinput listener threw");
    })
  );
  await field.focus();
  await page.keyboard.insertText(WORDS);
  await expect(field).toHaveValue(WORDS);
});
