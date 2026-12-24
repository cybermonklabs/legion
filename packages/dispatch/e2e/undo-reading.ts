import { modKey } from "./keyboard-palette";
import type { Locator, Page } from "./test";

export const SELECT_ALL = "ControlOrMeta+a";

export async function chords(
  page: Page
): Promise<{ readonly redo: string; readonly undo: string }> {
  const mod = await modKey(page);
  return { redo: `${mod}+Shift+z`, undo: `${mod}+z` };
}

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

export function at(value: string, start = value.length, end = start): Reading {
  return { end, start, value };
}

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

export function selected(
  value: string,
  start: number,
  end: number,
  direction: "backward" | "forward"
): DirectedReading {
  return { direction, end, start, value };
}

export async function pressKey(page: Page, key: string): Promise<void> {
  if (key.length === 1) await page.keyboard.type(key);
  else await page.keyboard.press(key);
}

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

export function shownNewMarks(page: Page): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .getByText("New", { exact: true })
    .filter({ visible: true });
}

export function liveComposer(page: Page): Locator {
  return page.getByTestId("agent-composer").locator("textarea");
}
