/** What `textarea-undo.e2e.ts` reads of a box and presses into it: the box's text and selection
 *  (`Reading`), the keys it presses, and the boxes it reaches on more than one page. */
import { modKey } from "./keyboard-palette";
import type { Locator, Page } from "./test";

/** Select All, the engine's own command, in the chord of the machine the browser runs on, which
 *  `ControlOrMeta` picks. */
export const SELECT_ALL = "ControlOrMeta+a";

/** Undo's and Redo's chords as a Dispatch box reads them (`undoKeyOf`): Cmd where the page's user
 *  agent names a Mac, as Playwright's WebKit's does on any machine, and Ctrl elsewhere (`modKey`).
 *  `ControlOrMeta` picks by the machine instead, so in that WebKit it presses Ctrl, which reaches
 *  the box only through WebKit's own Undo and Redo commands, and only while WebKit holds an edit
 *  of its own to take back or give back. */
export async function chords(
  page: Page
): Promise<{ readonly redo: string; readonly undo: string }> {
  const mod = await modKey(page);
  return { redo: `${mod}+Shift+z`, undo: `${mod}+z` };
}

/** Where a box stands: its text and its selection. */
export interface Reading {
  readonly end: number;
  readonly start: number;
  readonly value: string;
}

export function reading(field: Locator): Promise<Reading> {
  return field.evaluate((node) => {
    if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    return { end: node.selectionEnd, start: node.selectionStart, value: node.value };
  });
}

/** A reading of `value` with the caret at `start`, its end unless given, or `[start, end)`
 *  selected. */
export function at(value: string, start = value.length, end = start): Reading {
  return { end, start, value };
}

/** A `Reading` with the end its selection moves from (`selectionDirection`). */
interface DirectedReading extends Reading {
  readonly direction: string;
}

export function directedReading(field: Locator): Promise<DirectedReading> {
  return field.evaluate((node) => {
    if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    return {
      direction: node.selectionDirection,
      end: node.selectionEnd,
      start: node.selectionStart,
      value: node.value,
    };
  });
}

/** A directed reading of `value` with `[start, end)` selected in `direction`. */
export function selected(
  value: string,
  start: number,
  end: number,
  direction: "backward" | "forward"
): DirectedReading {
  return { direction, end, start, value };
}

/** Presses `key` in whatever holds the page's focus, moving no focus first: a character as typed,
 *  any other key as pressed. */
export async function pressKey(page: Page, key: string): Promise<void> {
  if (key.length === 1) await page.keyboard.type(key);
  else await page.keyboard.press(key);
}

/** Presses each of `keys` as `pressKey` does, and reads `field` after each. */
export async function readKeys(
  page: Page,
  field: Locator,
  keys: readonly string[]
): Promise<Reading[]> {
  const readings: Reading[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    readings.push(await reading(field));
  }
  return readings;
}

/** Presses each of `keys` as `readKeys` does, and reads `field` after each with its selection's
 *  direction (`directedReading`). */
export async function readDirectedKeys(
  page: Page,
  field: Locator,
  keys: readonly string[]
): Promise<DirectedReading[]> {
  const readings: DirectedReading[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    readings.push(await directedReading(field));
  }
  return readings;
}

/** `field` read now, then after each of `undos` presses of `undo`. */
export async function undoAndRead(field: Locator, undos: number, undo: string): Promise<Reading[]> {
  const readings = [await reading(field)];
  for (let pressed = 0; pressed < undos; pressed += 1) {
    await field.press(undo);
    readings.push(await reading(field));
  }
  return readings;
}

export function commentBox(page: Page): Locator {
  return page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("textbox", { exact: true, name: "Comment" });
}

/** The Conversation's `New` marks that show. */
export function shownNewMarks(page: Page): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .getByText("New", { exact: true })
    .filter({ visible: true });
}

export function liveComposer(page: Page): Locator {
  return page.getByTestId("agent-composer").locator("textarea");
}
