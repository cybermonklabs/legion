/**
 * Where the reader is in the agent live view's transcript, read from the page with no state of its
 * own: the turn at the top of the viewport (the place the follow hook keeps, `rememberTurn`), the
 * line the reader reads under its middle (`lineAt`) and the block at their reading line
 * (`readingLineAt`), each led by the text position it runs through in its turn's part, holding a
 * line in place (`holdTheLine`), and the turns the transcript draws; and the holds out on the
 * reader's line, which say which of those lines is held (`LineHolds`). `use-live-follow.ts` keeps
 * what it reads from one commit to the next, and the holds; this file only reads the page, and
 * moves the box with `moveTheBox`.
 */
import { moveTheBox } from "../doc/readers-place";
import type { LivePlace } from "./live-views";

const TURN_ID_ATTRIBUTE = "data-message-id";
const DISPATCH_TURN_ATTRIBUTE = "data-dispatch-turn";
const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
/** The index of a part in its message, on the element each of a turn's forms draws the part in
 *  (`TurnPart`). */
export const TURN_PART_ATTRIBUTE = "data-turn-part";
/** On a held turn's box while its words are laid out ahead of the reader (`heldLayouts`), which
 *  sets its height with no change to what the page holds. */
export const HELD_LAYOUT_ATTRIBUTE = "data-held-layout";
/** The changes to the rows the follow hook holds the reader's place across in the task they land
 *  in: what the rows hold, and a held box's layout (`HELD_LAYOUT_ATTRIBUTE`). */
export const ROW_CHANGES: MutationObserverInit = {
  attributeFilter: [HELD_LAYOUT_ATTRIBUTE],
  characterData: true,
  childList: true,
  subtree: true,
};
/** How far down from the point it starts at the probe below walks, and in what steps, while it
 *  lands on nothing a turn owns; the reader's place starts it just inside the viewport's top
 *  edge. */
const PROBE_INSET_PX = 1;
const PROBE_STEPS = 5;
const PROBE_STEP_PX = 8;

/**
 * What `found` answers for the first point down the middle of the viewport `rect`, from `from` px
 * under its top edge in small steps as far as `to`, that it answers anything for, with the height
 * of that point. A hit test rather than a `getBoundingClientRect` scan over every turn, the choice
 * `features/shell/ViewportAnchor.tsx`'s `rowAtCenter` documents for the issue list and for the
 * same reason: this runs on every scroll event a scrolled-back reader makes, and a scan forces a
 * layout read per turn above them. A point that lands between two turns walks downward, so the
 * answer there is the turn below - the one being read into.
 */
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

/** The turn the viewport shows at its top edge. */
function turnAt(element: HTMLElement, rect: DOMRect): HTMLElement | null {
  return probeDown(rect, PROBE_INSET_PX, PROBE_INSET_PX + PROBE_STEPS * PROBE_STEP_PX, (at) => {
    const turn = at.closest<HTMLElement>(TURN_SELECTOR);
    return turn !== null && element.contains(turn) ? turn : null;
  });
}

/** The topmost turn the viewport shows any part of, with its offset from the viewport's top
 *  edge. */
export function rememberTurn(element: HTMLElement): LivePlace | null {
  const rect = element.getBoundingClientRect();
  // Every probe missing is a viewport nothing can hit-test - one scrolled off the screen, or a
  // DOM with no layout at all - where the first turn is still a place to remember: losing the
  // place outright would send the reader to the live end at the next rebuild.
  const turn = turnAt(element, rect) ?? element.querySelector<HTMLElement>(TURN_SELECTOR);
  const id = turn?.getAttribute(TURN_ID_ATTRIBUTE) ?? null;
  if (turn === null || id === null) return null;
  const top = turn.getBoundingClientRect().top - rect.top;
  const dispatchTurn = turn.getAttribute(DISPATCH_TURN_ATTRIBUTE);
  return dispatchTurn === null ? { id, top } : { dispatchTurn, id, top };
}

/** An element of the reader's line, or, with `letter`, the text position in its words the line
 *  runs through: how many of their letters and digits stand before it (`letterAt`). */
interface LinePoint {
  readonly element: Element;
  readonly letter?: number;
}

/**
 * The reader's line as `useLiveFollow`'s `holdLine` holds it: the element under it and each of
 * that element's ancestors up to its turn, nearest first, each with its offset from the viewport's
 * top edge. A swap replaces the element it happens in, so the hold keeps the nearest that is still
 * on the page. Ahead of them stands the text position the line runs through in its turn's part
 * (`TURN_PART_ATTRIBUTE`), with the offset of that position's line: a swap and each format draw
 * the part's words anew, those above the line taller or shorter, so holding the part's top, or a
 * block's that holds more than one line, would carry the words at the line off by as much.
 */
export type HeldLine = readonly (LinePoint & { readonly top: number })[];

/** What a text position in a part is counted in: its letters and digits, which its held words and
 *  each drawing of its full form hold alike, where their spaces, line breaks and Markdown's marks
 *  differ. */
const LETTER = /[\p{L}\p{N}]/gu;

function lettersIn(text: string): number {
  return text.match(LETTER)?.length ?? 0;
}

/** The text nodes of `root` the page shows: none in a `hidden` element, as a full body that waits
 *  for its formatting under its held words is (`MarkdownText`). */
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

/** The box of the letter or digit at `index` of `text`, `length` code units long. */
function letterBox(text: Text, index: number, length: number): DOMRect {
  const range = document.createRange();
  range.setStart(text, index);
  range.setEnd(text, index + length);
  return range.getBoundingClientRect();
}

/** The text position at the height `y` in the words of `part`: how many of their letters and
 *  digits stand before the first whose line reaches below `y`, or before the last where none does;
 *  none where the part holds no words. Read from the letters' boxes rather than a caret put at a
 *  point, which, as the hit test, misses the words of a turn the browser skips as it comes on
 *  screen (`content-visibility: auto`). */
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

/** The part of `turn` whose box spans the height `y`: the part a hit test misses where the browser
 *  skips the turn's contents as it comes on screen, and lands on the turn's own box. */
function partAt(turn: Element, y: number): Element | undefined {
  return [...turn.querySelectorAll(`[${TURN_PART_ATTRIBUTE}]`)].find((part) => {
    if (part.closest(TURN_SELECTOR) !== turn) return false;
    const { bottom, top } = part.getBoundingClientRect();
    return top <= y && y < bottom;
  });
}

/** Where the letter or digit `letter` of the words of `part` stands, its box's top; none where
 *  they hold fewer. */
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

/** Where `point` stands: its element's top, or its text position's. */
function pointTop({ element, letter }: LinePoint): number | undefined {
  return letter === undefined ? element.getBoundingClientRect().top : letterTop(element, letter);
}

/** Whether a point of a held line is on the page of the viewport `element`: its element, and its
 *  text position in that element's words. */
export function onThePage(element: HTMLElement, point: LinePoint): boolean {
  return (
    point.element.isConnected &&
    element.contains(point.element) &&
    (point.letter === undefined || letterTop(point.element, point.letter) !== undefined)
  );
}

/** The reader's line through `under`, led by the text position at the height `y` in the part of
 *  its turn it runs through, where it has one there. */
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

/** Each of `line`'s points still on the page, with its offset from the viewport's top edge as it
 *  stands now. */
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

/** A held line none of whose elements is on the page any more, as one in a turn that swapped from
 *  its held form to its full one (`FullTurn`): the same part of the turn's new element
 *  (`TURN_PART_ATTRIBUTE`) where the old part stood, led by the same text position in its words,
 *  then the turn's new element where the old one stood. Null where the turn has left the page
 *  too. */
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

/** The line of a reader at the top of the thread: the top itself, so what stands above its first
 *  turn ("Load earlier turns") stays on screen while the turns under it format. */
export const THE_TOP = "top";

/** The reader's line: what the viewport shows under its middle, or the top for a reader there. A
 *  point between two turns walks down to the turn below, as far as a quarter of the viewport. */
export function lineAt(element: HTMLElement): HeldLine | typeof THE_TOP | null {
  if (element.scrollTop <= 0) return THE_TOP;
  const rect = element.getBoundingClientRect();
  return probeDown(rect, rect.height / 2, rect.height * 0.75, (at, y) =>
    lineThrough(element, at, y)
  );
}

/** What the reading line climbs to from the element under it, the nearest inside its turn: a
 *  paragraph, a list item, a code block or a held reasoning part's block (`ReasoningBody`). */
const READING_BLOCKS = "p, li, pre, [data-markdown-held]";

/** The block at the reader's reading line, a third of the way down the viewport, with each of its
 *  ancestors up to its turn as `lineThrough` holds them. A point between two turns walks down to
 *  the turn below, and a point in a turn but in none of its blocks, as the gap between two
 *  paragraphs, walks down to the next block of that turn; a turn with no block there is held
 *  through the element first under the line, so its part (`TURN_PART_ATTRIBUTE`) is held with it
 *  across a swap, as a held form's plain text is. */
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

/** The holds out on the reader's line (`useLiveFollow`'s `holdLine`), and the line they keep. */
export class LineHolds {
  #all = 0;
  #swaps = 0;

  /** Whether a hold is out. */
  get out(): boolean {
    return this.#all > 0;
  }

  /** Takes a hold, a turn's swap from its held form where `swap`. `first` is whether it changes
   *  which line the holds keep, so the line is taken afresh, and `only` whether no other is out. */
  take(swap: boolean): { first: boolean; only: boolean } {
    this.#all += 1;
    if (swap) this.#swaps += 1;
    return { first: this.#all === 1 || (swap && this.#swaps === 1), only: this.#all === 1 };
  }

  /** Lets a hold `take` took go; whether none is out now. */
  release(swap: boolean): boolean {
    this.#all -= 1;
    if (swap) this.#swaps -= 1;
    return this.#all === 0;
  }

  /** The line the holds out keep in `element`, none where none is out: the block at the reading
   *  line while a swap's is out, since the swapped turns' heights were only estimated and what the
   *  reader reads keeps its place however the turns between it and the middle change; else what
   *  the viewport shows under its middle; the top for a reader there. After a scroll that was not
   *  the reader's own (`jumped`: a link, a find), a swap's hold keeps the top of the turn at the
   *  reading line instead: the reader's place is what the jump brought into view, not the words
   *  that happen to stand a third down the screen. */
  lineIn(element: HTMLElement, jumped = false): HeldLine | typeof THE_TOP | null {
    if (this.#all === 0) return null;
    if (this.#swaps === 0 || element.scrollTop <= 0) return lineAt(element);
    const line = readingLineAt(element);
    return jumped ? (line?.slice(-1) ?? null) : line;
  }
}

/** How far the line's point `kept` stands below where the line holds it, in px. */
function offsetOf(element: HTMLElement, kept: HeldLine[number]): number {
  const top = pointTop(kept);
  return top === undefined ? 0 : top - element.getBoundingClientRect().top - kept.top;
}

/**
 * Moves the box so that `kept`, the nearest of the line's points still on the page, stands where
 * the line holds it, and answers the line as it stands then. What grew inside an ancestor above
 * the kept point stays where it now stands, should the kept point go and that ancestor be held
 * in its place. A move the scroll range cut short leaves the kept point off its place: the line
 * is still where the reader had it, and each ancestor is held where the whole move would have put
 * it.
 */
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

/** Whether the turns on screen are exactly these ids, in this order. */
export function showsIds(element: HTMLElement, ids: readonly string[]): boolean {
  const shown = renderedIds(element);
  return shown.length === ids.length && shown.every((id, index) => id === ids[index]);
}

/** The turn a place names: the one under its own id, else the Dispatch turn its Send was stored
 *  as. Not a `[data-message-id="…"]` selector: the key is the session's to choose, and nothing
 *  promises it is a valid CSS string. */
export function placedTurn(element: HTMLElement, place: LivePlace): HTMLElement | undefined {
  let fallback: HTMLElement | undefined;
  for (const candidate of element.querySelectorAll<HTMLElement>(TURN_SELECTOR)) {
    const id = candidate.getAttribute(TURN_ID_ATTRIBUTE);
    if (id === place.id) return candidate;
    if (id === place.dispatchTurn) fallback = candidate;
  }
  return fallback;
}

/**
 * Whether the view still waits for the transcript it is to put a reader back into: it holds a
 * place and draws no turn at all.
 *
 * The shell mounts a view that wakes before its session has answered its subscription, and a
 * rebuild reaches the DOM a commit after the ids that carried it, so an empty scroller is a
 * state every waking view passes through. It is trivially at its live end (`use-live-follow.ts`'s
 * `atLiveEnd`) and holds no turn to measure, which makes it evidence neither that the reader is
 * following nor that the turn they were on is gone - and reading it as either forgets where they
 * were, the place R2 keeps across a sleep. So nothing is decided there: the commit that draws the
 * turns decides, with the turns in hand.
 */
export function awaitingTurns(element: HTMLElement, place: LivePlace | null): boolean {
  return place !== null && element.querySelector(TURN_SELECTOR) === null;
}
