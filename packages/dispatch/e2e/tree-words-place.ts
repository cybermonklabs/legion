import type { Locator, Page } from "./test";

export const FIELD_STATES = [
  { height: 1300, line: 22, touch: false, width: 1440 },
  { height: 1300, line: 24, touch: true, width: 1024 },
  { height: 1300, line: 24, touch: true, width: 390 },
] as const;

const WORDS =
  "A store whose readers agree, each reading its own lease, and giving it back when the lease runs out, so that no reader is left holding one, and the next reader finds it free.".split(
    " "
  );

export interface WordsPlace {
  readonly height: number;
  readonly line: number;
  readonly top: number;
}

function tenth(size: number): number {
  return Math.round(size * 10) / 10;
}

export async function wordsPlace(words: Locator): Promise<WordsPlace> {
  const read = await words.evaluate((element) => {
    const { lineHeight, paddingTop } = getComputedStyle(element);
    const box = element.getBoundingClientRect();
    return {
      height: box.height,
      line: Number.parseFloat(lineHeight),
      top: box.top + Number.parseFloat(paddingTop),
    };
  });
  return { height: tenth(read.height), line: tenth(read.line), top: tenth(read.top) };
}

export interface Point {
  readonly x: number;
  readonly y: number;
}

export function beforeLetter(words: Locator, text: string, letter: number): Promise<Point> {
  return words.evaluate(
    (root, { letter, text }) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const at = node.textContent?.indexOf(text) ?? -1;
        if (at < 0) continue;
        const range = document.createRange();
        range.setStart(node, at + letter);
        range.setEnd(node, at + letter + 1);
        const box = range.getBoundingClientRect();
        return { x: box.left + 1, y: box.top + box.height / 2 };
      }
      throw new Error(`no text holds ${text}`);
    },
    { letter, text }
  );
}

export async function pressEnd(page: Page, words: Locator, touch = false): Promise<void> {
  const { x, y } = await words.evaluate((root) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    let last: DOMRect | undefined;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const end = (node.textContent ?? "").trimEnd().length;
      if (end === 0) continue;
      range.setStart(node, end - 1);
      range.setEnd(node, end);
      last = [...range.getClientRects()].at(-1) ?? last;
    }
    if (last === undefined) throw new Error("the words draw no text");
    return { x: last.right - 1, y: last.top + last.height / 2 };
  });
  if (touch) await page.touchscreen.tap(x, y);
  else await page.mouse.click(x, y);
}

export async function topOf(row: Locator): Promise<number> {
  return tenth(await row.evaluate((element) => element.getBoundingClientRect().top));
}

export async function writeUntilLines(field: Locator, lines: number): Promise<string> {
  const { height, line } = await wordsPlace(field);
  const words = Array.from({ length: lines }, () => WORDS).flat();
  for (let count = 1; count <= words.length; count += 1) {
    const typed = words.slice(0, count).join(" ");
    await field.fill(typed);
    const grown = (await wordsPlace(field)).height;
    if (grown >= height + (lines - 1) * line) return typed;
  }
  throw new Error(`the words never filled ${lines} lines`);
}

export function writeUntilTwoLines(field: Locator): Promise<string> {
  return writeUntilLines(field, 2);
}
