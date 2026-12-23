import { moveTheBox } from "../doc/readers-place";
import type { LivePlace } from "./live-views";

const TURN_ID_ATTRIBUTE = "data-message-id";
const DISPATCH_TURN_ATTRIBUTE = "data-dispatch-turn";
const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
export const TURN_PART_ATTRIBUTE = "data-turn-part";
export const HELD_LAYOUT_ATTRIBUTE = "data-held-layout";
export const ROW_CHANGES: MutationObserverInit = {
  attributeFilter: [HELD_LAYOUT_ATTRIBUTE],
  characterData: true,
  childList: true,
  subtree: true,
};
const PROBE_INSET_PX = 1;
const PROBE_STEPS = 5;
const PROBE_STEP_PX = 8;

function probeDown<T>(
  rect: DOMRect,
  from: number,
  to: number,
  found: (at: Element, y: number) => T | null
): T | null {
  const x = rect.left + rect.width / 2;
  for (let offset = from; offset <= to; offset += PROBE_STEP_PX) {
    const y = rect.top + offset;
    const at = document.elementFromPoint(x, y);
    const answer = at === null ? null : found(at, y);
    if (answer !== null) return answer;
  }
  return null;
}

function turnAt(element: HTMLElement, rect: DOMRect): HTMLElement | null {
  return probeDown(rect, PROBE_INSET_PX, PROBE_INSET_PX + PROBE_STEPS * PROBE_STEP_PX, (at) => {
    const turn = at.closest<HTMLElement>(TURN_SELECTOR);
    return turn !== null && element.contains(turn) ? turn : null;
  });
}

export function rememberTurn(element: HTMLElement): LivePlace | null {
  const rect = element.getBoundingClientRect();
  const turn = turnAt(element, rect) ?? element.querySelector<HTMLElement>(TURN_SELECTOR);
  const id = turn?.getAttribute(TURN_ID_ATTRIBUTE) ?? null;
  if (turn === null || id === null) return null;
  const top = turn.getBoundingClientRect().top - rect.top;
  const dispatchTurn = turn.getAttribute(DISPATCH_TURN_ATTRIBUTE);
  return dispatchTurn === null ? { id, top } : { dispatchTurn, id, top };
}

interface LinePoint {
  readonly element: Element;
  readonly letter?: number;
}

export type HeldLine = readonly (LinePoint & { readonly top: number })[];

const LETTER = /[\p{L}\p{N}]/gu;

function lettersIn(text: string): number {
  return text.match(LETTER)?.length ?? 0;
}

function shownTexts(root: Element): Text[] {
  const walker = document.createTreeWalker(
    root,
    NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT,
    (node) =>
      !(node instanceof Element)
        ? NodeFilter.FILTER_ACCEPT
        : node.hasAttribute("hidden")
          ? NodeFilter.FILTER_REJECT
          : NodeFilter.FILTER_SKIP
  );
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof Text) texts.push(node);
  }
  return texts;
}

function letterBox(text: Text, index: number, length: number): DOMRect {
  const range = document.createRange();
  range.setStart(text, index);
  range.setEnd(text, index + length);
  return range.getBoundingClientRect();
}

function letterAt(part: Element, y: number): number | undefined {
  const letters: { index: number; length: number; text: Text }[] = [];
  for (const text of shownTexts(part)) {
    for (const match of text.data.matchAll(LETTER)) {
      letters.push({ index: match.index, length: match[0].length, text });
    }
  }
  if (letters.length === 0) return undefined;
  let low = 0;
  let high = letters.length - 1;
  while (low < high) {
    const middle = (low + high) >>> 1;
    const { index, length, text } = letters[middle];
    if (letterBox(text, index, length).bottom <= y) low = middle + 1;
    else high = middle;
  }
  return low;
}

function partAt(turn: Element, y: number): Element | undefined {
  return [...turn.querySelectorAll(`[${TURN_PART_ATTRIBUTE}]`)].find((part) => {
    if (part.closest(TURN_SELECTOR) !== turn) return false;
    const { bottom, top } = part.getBoundingClientRect();
    return top <= y && y < bottom;
  });
}

function letterTop(part: Element, letter: number): number | undefined {
  let count = 0;
  for (const text of shownTexts(part)) {
    const here = lettersIn(text.data);
    if (count + here <= letter) {
      count += here;
      continue;
    }
    for (const match of text.data.matchAll(LETTER)) {
      if (count === letter) return letterBox(text, match.index, match[0].length).top;
      count += 1;
    }
  }
  return undefined;
}

function pointTop({ element, letter }: LinePoint): number | undefined {
  return letter === undefined ? element.getBoundingClientRect().top : letterTop(element, letter);
}

export function onThePage(element: HTMLElement, point: LinePoint): boolean {
  return (
    point.element.isConnected &&
    element.contains(point.element) &&
    (point.letter === undefined || letterTop(point.element, point.letter) !== undefined)
  );
}

export function lineThrough(element: HTMLElement, under: Element, y?: number): HeldLine | null {
  const turn = under.closest(TURN_SELECTOR);
  if (turn === null || !element.contains(turn)) return null;
  const line: LinePoint[] = [];
  for (let at: Element | null = under; at !== null; at = at.parentElement) {
    line.push({ element: at });
    if (at === turn) break;
  }
  if (y === undefined) return measuredLine(element, line);
  const inLine = line.find(({ element: on }) => on.hasAttribute(TURN_PART_ATTRIBUTE))?.element;
  const part = inLine ?? partAt(turn, y);
  if (part === undefined) return measuredLine(element, line);
  const letter = letterAt(part, y);
  return measuredLine(element, [
    ...(letter === undefined ? [] : [{ element: part, letter }]),
    ...(inLine === undefined ? [{ element: part }] : []),
    ...line,
  ]);
}

export function measuredLine(element: HTMLElement, line: readonly LinePoint[]): HeldLine {
  const edge = element.getBoundingClientRect().top;
  const measured: (LinePoint & { top: number })[] = [];
  for (const { element: on, letter } of line) {
    if (!on.isConnected || !element.contains(on)) continue;
    const top = pointTop({ element: on, letter });
    if (top === undefined) continue;
    measured.push(
      letter === undefined
        ? { element: on, top: top - edge }
        : { element: on, letter, top: top - edge }
    );
  }
  return measured;
}

export function relinedTurn(element: HTMLElement, line: HeldLine): HeldLine | null {
  const turn = line.at(-1);
  const id = turn?.element.getAttribute(TURN_ID_ATTRIBUTE);
  if (turn === undefined || id == null) return null;
  const now = [...element.querySelectorAll(TURN_SELECTOR)].find(
    (each) => each.getAttribute(TURN_ID_ATTRIBUTE) === id
  );
  if (now === undefined) return null;
  const inPart = ({ element: on }: HeldLine[number]) => on.hasAttribute(TURN_PART_ATTRIBUTE);
  const part = line.find((point) => point.letter === undefined && inPart(point));
  const index = part?.element.getAttribute(TURN_PART_ATTRIBUTE);
  const partNow = [...now.querySelectorAll(`[${TURN_PART_ATTRIBUTE}="${index}"]`)].find(
    (each) => each.closest(TURN_SELECTOR) === now
  );
  if (part === undefined || partNow === undefined) return [{ element: now, top: turn.top }];
  const letter = line.find((point) => point.letter !== undefined && inPart(point));
  return [
    ...(letter?.letter === undefined
      ? []
      : [{ element: partNow, letter: letter.letter, top: letter.top }]),
    { element: partNow, top: part.top },
    { element: now, top: turn.top },
  ];
}

export const THE_TOP = "top";

export function lineAt(element: HTMLElement): HeldLine | typeof THE_TOP | null {
  if (element.scrollTop <= 0) return THE_TOP;
  const rect = element.getBoundingClientRect();
  return probeDown(rect, rect.height / 2, rect.height * 0.75, (at, y) =>
    lineThrough(element, at, y)
  );
}

const READING_BLOCKS = "p, li, pre, [data-markdown-held]";

export function readingLineAt(element: HTMLElement): HeldLine | null {
  const rect = element.getBoundingClientRect();
  const x = rect.left + rect.width / 2;
  let landed: Element | null = null;
  let under: { at: Element; y: number } | null = null;
  for (let step = 0; step <= PROBE_STEPS; step += 1) {
    const y = rect.top + rect.height / 3 + step * PROBE_STEP_PX;
    const at = document.elementFromPoint(x, y);
    const turn = at?.closest(TURN_SELECTOR) ?? null;
    if (at === null || turn === null || !element.contains(turn)) {
      if (landed === null) continue;
      break;
    }
    if (landed !== null && turn !== landed) break;
    landed = turn;
    under ??= { at, y };
    const block = at.closest(READING_BLOCKS);
    if (block !== null && turn.contains(block)) return lineThrough(element, block, y);
  }
  return under === null ? null : lineThrough(element, under.at, under.y);
}

export class LineHolds {
  #all = 0;
  #swaps = 0;

  get out(): boolean {
    return this.#all > 0;
  }

  take(swap: boolean): { first: boolean; only: boolean } {
    this.#all += 1;
    if (swap) this.#swaps += 1;
    return { first: this.#all === 1 || (swap && this.#swaps === 1), only: this.#all === 1 };
  }

  release(swap: boolean): boolean {
    this.#all -= 1;
    if (swap) this.#swaps -= 1;
    return this.#all === 0;
  }

  lineIn(element: HTMLElement, jumped = false): HeldLine | typeof THE_TOP | null {
    if (this.#all === 0) return null;
    if (this.#swaps === 0 || element.scrollTop <= 0) return lineAt(element);
    const line = readingLineAt(element);
    return jumped ? (line?.slice(-1) ?? null) : line;
  }
}

function offsetOf(element: HTMLElement, kept: HeldLine[number]): number {
  const top = pointTop(kept);
  return top === undefined ? 0 : top - element.getBoundingClientRect().top - kept.top;
}

export function holdTheLine(
  element: HTMLElement,
  held: HeldLine,
  kept: HeldLine[number]
): HeldLine {
  moveTheBox(element, offsetOf(element, kept));
  const short = offsetOf(element, kept);
  return measuredLine(element, held).map((point) => ({ ...point, top: point.top - short }));
}

export function renderedIds(element: HTMLElement): readonly string[] {
  return [...element.querySelectorAll<HTMLElement>(TURN_SELECTOR)].map(
    (turn) => turn.getAttribute(TURN_ID_ATTRIBUTE) ?? ""
  );
}

export function showsIds(element: HTMLElement, ids: readonly string[]): boolean {
  const shown = renderedIds(element);
  return shown.length === ids.length && shown.every((id, index) => id === ids[index]);
}

export function placedTurn(element: HTMLElement, place: LivePlace): HTMLElement | undefined {
  let fallback: HTMLElement | undefined;
  for (const candidate of element.querySelectorAll<HTMLElement>(TURN_SELECTOR)) {
    const id = candidate.getAttribute(TURN_ID_ATTRIBUTE);
    if (id === place.id) return candidate;
    if (id === place.dispatchTurn) fallback = candidate;
  }
  return fallback;
}

export function awaitingTurns(element: HTMLElement, place: LivePlace | null): boolean {
  return place !== null && element.querySelector(TURN_SELECTOR) === null;
}
