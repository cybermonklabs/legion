import { moveTheBox } from "../doc/readers-place";
import type { LivePlace } from "./live-views";

const TURN_ID_ATTRIBUTE = "data-message-id";
const DISPATCH_TURN_ATTRIBUTE = "data-dispatch-turn";
const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
export const TURN_PART_ATTRIBUTE = "data-turn-part";
export const HELD_LAYOUT_ATTRIBUTE = "data-held-layout";
/** On the thread, the point the last hold kept the page by (`keptBy`), for a row or a probe to
 *  read which one a swap fell back to. */
export const HELD_BY_ATTRIBUTE = "data-held-by";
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

/** The place of the turn at the top of the viewport, or of turn `jumped`, which a jump put on the
 *  screen, where it is drawn. */
export function rememberTurn(element: HTMLElement, jumped: string | null = null): LivePlace | null {
  const rect = element.getBoundingClientRect();
  const turn =
    (jumped === null ? null : turnById(element, jumped)) ??
    turnAt(element, rect) ??
    element.querySelector<HTMLElement>(TURN_SELECTOR);
  const id = turn?.getAttribute(TURN_ID_ATTRIBUTE) ?? null;
  if (turn === null || id === null) return null;
  const top = turn.getBoundingClientRect().top - rect.top;
  const dispatchTurn = turn.getAttribute(DISPATCH_TURN_ATTRIBUTE);
  return dispatchTurn === null ? { id, top } : { dispatchTurn, id, top };
}

/** `place` measured again while its turn still crosses the top of the viewport: the place
 *  `rememberTurn` would take there, without its hit tests. */
export function rememberedAgain(element: HTMLElement, place: LivePlace): LivePlace | null {
  const turn = turnById(element, place.id);
  if (turn === null) return null;
  const edge = element.getBoundingClientRect().top;
  const { bottom, top } = turn.getBoundingClientRect();
  return top <= edge && bottom > edge ? { ...place, top: top - edge } : null;
}

/** A place in a part's words: how many letters and digits stand before it, the ones that end at
 *  it and the ones from it on, by which it is found again where a part's words are drawn anew with
 *  other letters at it or above it (a reference's name for its address, a snippet). */
interface TextPlace {
  readonly index: number;
  readonly lead: string;
  readonly run: string;
}

interface LinePoint {
  readonly element: Element;
  readonly letter?: TextPlace;
}

export type HeldLine = readonly (LinePoint & { readonly top: number })[];

const NOT_LETTERS = /[^\p{L}\p{N}]+/gu;
const RUN_LETTERS = 16;

function lettersOf(text: string): string {
  return text.replace(NOT_LETTERS, "");
}

// A hold reads every text node of a part several times over, and a part's words hardly change
// between those reads.
const lettersOfText = new WeakMap<Text, { readonly data: string; readonly letters: string }>();

function textLetters(text: Text): string {
  const data = text.data;
  const kept = lettersOfText.get(text);
  if (kept !== undefined && kept.data === data) return kept.letters;
  const letters = lettersOf(data);
  lettersOfText.set(text, { data, letters });
  return letters;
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

function boxOf(text: Text, from: number, to: number): DOMRect | undefined {
  const range = document.createRange();
  range.setStart(text, from);
  range.setEnd(text, to);
  return range.getClientRects().length === 0 ? undefined : range.getBoundingClientRect();
}

/** The first index below `count` whose box ends below `y`, `count` where none does. An index with
 *  no box (text in a closed details, a character that is no letter) is stepped over: the search
 *  reads the nearest one with a box. */
function firstBelow(
  count: number,
  y: number,
  boxAt: (index: number) => DOMRect | undefined
): number {
  let low = 0;
  let high = count;
  const nearest = (from: number): { at: number; drawn: DOMRect } | undefined => {
    for (let step = 0; from - step >= low || from + step < high; step += 1) {
      for (const at of step === 0 ? [from] : [from + step, from - step]) {
        if (at < low || at >= high) continue;
        const drawn = boxAt(at);
        if (drawn !== undefined) return { at, drawn };
      }
    }
    return undefined;
  };
  while (low < high) {
    const probe = nearest((low + high) >>> 1);
    if (probe === undefined) return high;
    if (probe.drawn.bottom <= y) low = probe.at + 1;
    else high = probe.at;
  }
  return low;
}

const ONE_LETTER = /^[\p{L}\p{N}]$/u;

function letterBoxAt(text: Text, offset: number): DOMRect | undefined {
  const code = text.data.codePointAt(offset);
  if (code === undefined) return undefined;
  const letter = String.fromCodePoint(code);
  return ONE_LETTER.test(letter) ? boxOf(text, offset, offset + letter.length) : undefined;
}

/** Reads the boxes of the words, not a caret from a point: the browser hit-tests a held box whose
 *  contents `content-visibility` skips as the box itself. */
function letterAt(part: Element, y: number): TextPlace | undefined {
  const texts = shownTexts(part);
  const first = firstBelow(texts.length, y, (at) => boxOf(texts[at], 0, texts[at].length));
  for (let at = first; at < texts.length; at += 1) {
    const text = texts[at];
    if (boxOf(text, 0, text.length) === undefined) continue;
    const offset = firstBelow(text.length, y, (each) => letterBoxAt(text, each));
    if (offset === text.length) continue;
    const lead =
      texts.slice(0, at).map(textLetters).join("") + lettersOf(text.data.slice(0, offset));
    let run = lettersOf(text.data.slice(offset));
    for (const after of texts.slice(at + 1)) {
      if (run.length >= RUN_LETTERS) break;
      run += textLetters(after);
    }
    return {
      index: lead.length,
      lead: lead.slice(-RUN_LETTERS),
      run: run.slice(0, RUN_LETTERS),
    };
  }
  return undefined;
}

function partAt(turn: Element, y: number): Element | undefined {
  return [...turn.querySelectorAll(`[${TURN_PART_ATTRIBUTE}]`)].find((part) => {
    if (part.closest(TURN_SELECTOR) !== turn) return false;
    const { bottom, top } = part.getBoundingClientRect();
    return top <= y && y < bottom;
  });
}

/** How many of `held`'s letters stand around `index` in `all`: the end of its lead before it and
 *  the start of its run from it. */
function agreement(all: string, held: TextPlace, index: number): number {
  let before = 0;
  const { lead, run } = held;
  while (before < lead.length && all[index - before - 1] === lead[lead.length - before - 1]) {
    before += 1;
  }
  let after = 0;
  while (after < run.length && all[index + after] === run[after]) after += 1;
  return before + after;
}

function* found(all: string, letters: string): Generator<number> {
  if (letters === "") return;
  for (let at = all.indexOf(letters); at >= 0; at = all.indexOf(letters, at + 1)) yield at;
}

/** The offset in `data` of its letter `nth`, counted from 0 in the letters `lettersOf` keeps: a
 *  match for each run of other characters, not one for each letter. */
function letterOffset(data: string, nth: number): number {
  let letters = 0;
  let from = 0;
  for (const gap of data.matchAll(NOT_LETTERS)) {
    if (letters + gap.index - from > nth) break;
    letters += gap.index - from;
    from = gap.index + gap[0].length;
  }
  return from + nth - letters;
}

/** The place `held` stands at in `part`'s words as they are now: where its run starts or the
 *  letters that ended at it end, whichever has the most of its letters around it (the nearest
 *  where it stood among equals, as a run repeats), with the top of its first letter that has a
 *  box; undefined where the words hold neither. */
function located(part: Element, held: TextPlace): { place: TextPlace; top: number } | undefined {
  const texts = shownTexts(part);
  const letters = texts.map(textLetters);
  const all = letters.join("");
  let index = -1;
  let most = -1;
  const weigh = (at: number) => {
    const agrees = agreement(all, held, at);
    if (
      agrees > most ||
      (agrees === most && Math.abs(at - held.index) < Math.abs(index - held.index))
    ) {
      index = at;
      most = agrees;
    }
  };
  for (const at of found(all, held.run)) weigh(at);
  for (const at of found(all, held.lead)) weigh(at + held.lead.length);
  if (index < 0) return undefined;
  const place = {
    index,
    lead: all.slice(Math.max(0, index - RUN_LETTERS), index),
    run: all.slice(index, index + RUN_LETTERS),
  };
  let count = 0;
  for (const [at, text] of texts.entries()) {
    const has = letters[at].length;
    count += has;
    if (has === 0 || count <= index) continue;
    const offset = letterOffset(text.data, Math.max(0, index - count + has));
    const letter = String.fromCodePoint(text.data.codePointAt(offset) ?? 0);
    const drawn = boxOf(text, offset, offset + letter.length);
    if (drawn !== undefined) return { place, top: drawn.top };
  }
  return undefined;
}

function pointTop({ element, letter }: LinePoint): number | undefined {
  return letter === undefined ? element.getBoundingClientRect().top : located(element, letter)?.top;
}

export function onThePage(element: HTMLElement, point: LinePoint): boolean {
  return (
    point.element.isConnected &&
    element.contains(point.element) &&
    (point.letter === undefined || located(point.element, point.letter) !== undefined)
  );
}

export function keptBy({ element, letter }: LinePoint): "block" | "part" | "turn" | "words" {
  if (letter !== undefined) return "words";
  if (element.hasAttribute(TURN_PART_ATTRIBUTE)) return "part";
  return element.hasAttribute(TURN_ID_ATTRIBUTE) ? "turn" : "block";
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
    if (letter === undefined) {
      measured.push({ element: on, top: on.getBoundingClientRect().top - edge });
      continue;
    }
    const found = located(on, letter);
    if (found !== undefined)
      measured.push({ element: on, letter: found.place, top: found.top - edge });
  }
  return measured;
}

function turnById(element: HTMLElement, id: string): HTMLElement | null {
  return element.querySelector<HTMLElement>(`[${TURN_ID_ATTRIBUTE}="${CSS.escape(id)}"]`);
}

export function relinedTurn(element: HTMLElement, line: HeldLine): HeldLine | null {
  const turn = line.at(-1);
  const id = turn?.element.getAttribute(TURN_ID_ATTRIBUTE);
  if (turn === undefined || id == null) return null;
  const now = turnById(element, id);
  if (now === null) return null;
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

const AT_THE_TOP_PX = 1;

/** What a jump none of the reader's inputs made went to, as far as the page reads it: a selection,
 *  a link's target or a focus, each only where it changed since the last scroll was observed, since
 *  one left from before names nothing the jump brought. The browser's find changes none of them. */
export class JumpTargets {
  #selection = false;
  #target = false;
  #focus = false;

  watch(): () => void {
    const selected = () => {
      this.#selection = true;
    };
    const targeted = () => {
      this.#target = true;
    };
    const focused = () => {
      this.#focus = true;
    };
    document.addEventListener("selectionchange", selected);
    window.addEventListener("hashchange", targeted);
    document.addEventListener("focusin", focused);
    return () => {
      document.removeEventListener("selectionchange", selected);
      window.removeEventListener("hashchange", targeted);
      document.removeEventListener("focusin", focused);
    };
  }

  seen(): void {
    this.#selection = false;
    this.#target = false;
    this.#focus = false;
  }

  /** The turn the jump brought to the screen: the one holding what changed, where that is on the
   *  screen, a link's target before the focus left on the link; else the turn whose top sits at the
   *  top of the screen, where a link or `scrollIntoView` puts its target; else the turn in the
   *  middle, where the browser's find puts its match. */
  turnIn(element: HTMLElement): string | null {
    const rect = element.getBoundingClientRect();
    const shown = (changed: boolean, node: Node | null | undefined): HTMLElement | null => {
      if (!changed) return null;
      const at = node instanceof Element ? node : (node?.parentElement ?? null);
      const turn = at?.closest<HTMLElement>(TURN_SELECTOR) ?? null;
      if (at === null || turn === null || !element.contains(turn)) return null;
      const { bottom, top } = at.getBoundingClientRect();
      return bottom > rect.top && top < rect.bottom ? turn : null;
    };
    const atTheTop = turnAt(element, rect);
    const turn =
      shown(this.#selection, getSelection()?.focusNode) ??
      shown(this.#target, document.querySelector(":target")) ??
      shown(this.#focus, document.activeElement) ??
      (atTheTop !== null &&
      Math.abs(atTheTop.getBoundingClientRect().top - rect.top) <= AT_THE_TOP_PX
        ? atTheTop
        : probeDown(rect, rect.height / 2, rect.height / 2 + PROBE_STEPS * PROBE_STEP_PX, (at) => {
            const middle = at.closest<HTMLElement>(TURN_SELECTOR);
            return middle !== null && element.contains(middle) ? middle : null;
          }));
    return turn?.getAttribute(TURN_ID_ATTRIBUTE) ?? null;
  }
}

export class LineHolds {
  #all = 0;
  #swaps = 0;
  #jumped: LivePlace | null = null;

  get out(): boolean {
    return this.#all > 0;
  }

  /** The place of the turn the last move of the page put on the screen where a jump made it
   *  (`JumpTargets`), as the jump put it; null where the reader's own scroll moved the page. */
  get jumped(): LivePlace | null {
    return this.#jumped;
  }

  jump(place: LivePlace | null): void {
    this.#jumped = place;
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

  /**
   * The line the holds out keep, `reading` the reading line where the reader's last scroll or the
   * last hold left it:
   * - a part formatting, with no swap: what stands under the middle of the viewport, or the top;
   * - a swap after a jump: the jumped turn's top, where the jump put it;
   * - a swap: the words at `reading`, since the turns the reader's scroll brought on screen may
   *   have been laid out since, and a read of the page would lay out the held words the swap
   *   replaces;
   * - a swap before any reading line was taken: the words at the reading line.
   */
  lineIn(element: HTMLElement, reading: HeldLine | null): HeldLine | typeof THE_TOP | null {
    if (this.#all === 0) return null;
    if (this.#swaps === 0 || element.scrollTop <= 0) return lineAt(element);
    const jumped = this.#jumped === null ? null : turnById(element, this.#jumped.id);
    if (jumped !== null) return measuredLine(element, [{ element: jumped }]);
    return reading ?? readingLineAt(element);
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
  const turn = turnById(element, place.id);
  if (turn !== null || place.dispatchTurn === undefined) return turn ?? undefined;
  return [
    ...element.querySelectorAll<HTMLElement>(
      `[${TURN_ID_ATTRIBUTE}="${CSS.escape(place.dispatchTurn)}"]`
    ),
  ].at(-1);
}

export function awaitingTurns(element: HTMLElement, place: LivePlace | null): boolean {
  return place !== null && element.querySelector(TURN_SELECTOR) === null;
}
