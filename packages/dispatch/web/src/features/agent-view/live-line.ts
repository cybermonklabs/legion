/**
 * Where the reader of the agent live view's transcript is, read off the page: the turn at the top
 * of the scroller, the line under its middle and the block at its reading line, each with its
 * offset from the scroller's top edge, and the move that puts a line back there. Nothing here
 * keeps state; `use-live-follow.ts` decides when each is read and held.
 */
import { moveTheBox } from "../doc/readers-place";
import type { LivePlace } from "./live-views";

export const TURN_ID_ATTRIBUTE = "data-message-id";
const DISPATCH_TURN_ATTRIBUTE = "data-dispatch-turn";
export const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
/** How far down from the point it starts at the probe below walks, and in what steps, while it
 *  lands on nothing a turn owns; the reader's place starts it just inside the viewport's top
 *  edge. */
const PROBE_INSET_PX = 1;
const PROBE_STEPS = 5;
const PROBE_STEP_PX = 8;

/**
 * The turn the viewport shows `offset` px under its top edge. A hit test rather than a
 * `getBoundingClientRect` scan over every turn, the choice `features/shell/ViewportAnchor.tsx`'s
 * `rowAtCenter` documents for the issue list and for the same reason: this runs on every scroll
 * event a scrolled-back reader makes, and a scan forces a layout read per turn above them. A
 * point that lands between two turns walks downward in small steps, so the answer there is the
 * turn below - the one being read into.
 */
function turnAt(element: HTMLElement, rect: DOMRect, offset: number): HTMLElement | null {
  const x = rect.left + rect.width / 2;
  for (let step = 0; step <= PROBE_STEPS; step += 1) {
    const at = document.elementFromPoint(x, rect.top + offset + step * PROBE_STEP_PX);
    const turn = at?.closest<HTMLElement>(TURN_SELECTOR) ?? null;
    if (turn !== null && element.contains(turn)) return turn;
  }
  return null;
}

/** The topmost turn the viewport shows any part of, with its offset from the viewport's top
 *  edge. */
export function rememberTurn(element: HTMLElement): LivePlace | null {
  const rect = element.getBoundingClientRect();
  // Every probe missing is a viewport nothing can hit-test - one scrolled off the screen, or a
  // DOM with no layout at all - where the first turn is still a place to remember: losing the
  // place outright would send the reader to the live end at the next rebuild.
  const turn =
    turnAt(element, rect, PROBE_INSET_PX) ?? element.querySelector<HTMLElement>(TURN_SELECTOR);
  const id = turn?.getAttribute(TURN_ID_ATTRIBUTE) ?? null;
  if (turn === null || id === null) return null;
  const top = turn.getBoundingClientRect().top - rect.top;
  const dispatchTurn = turn.getAttribute(DISPATCH_TURN_ATTRIBUTE);
  return dispatchTurn === null ? { id, top } : { dispatchTurn, id, top };
}

/**
 * The reader's line as `holdLine` holds it: the element under it and each of that element's
 * ancestors up to its turn, nearest first, each with its offset from the viewport's top edge. A
 * swap replaces the element it happens in, so the hold keeps the nearest that is still on the page.
 */
export type HeldLine = readonly { readonly element: Element; readonly top: number }[];

export function lineThrough(element: HTMLElement, under: Element): HeldLine | null {
  const turn = under.closest(TURN_SELECTOR);
  if (turn === null || !element.contains(turn)) return null;
  const line: Element[] = [];
  for (let at: Element | null = under; at !== null; at = at.parentElement) {
    line.push(at);
    if (at === turn) break;
  }
  return measuredLine(element, line);
}

/** Each of `line`'s elements still on the page, with its offset from the viewport's top edge as
 *  it stands now. */
export function measuredLine(element: HTMLElement, line: readonly Element[]): HeldLine {
  const edge = element.getBoundingClientRect().top;
  return line
    .filter((on) => on.isConnected && element.contains(on))
    .map((on) => ({ element: on, top: on.getBoundingClientRect().top - edge }));
}

/** A held line none of whose elements is on the page any more, as one in a turn that swapped from
 *  its held form to its full one (`FullTurn`): the turn's new element, held where the old one
 *  stood. Null where the turn has left the page too. */
export function relinedTurn(element: HTMLElement, line: HeldLine): HeldLine | null {
  const turn = line.at(-1);
  const id = turn?.element.getAttribute(TURN_ID_ATTRIBUTE);
  if (turn === undefined || id == null) return null;
  for (const now of element.querySelectorAll(TURN_SELECTOR)) {
    if (now.getAttribute(TURN_ID_ATTRIBUTE) === id) return [{ element: now, top: turn.top }];
  }
  return null;
}

/** The line of a reader at the top of the thread: the top itself, so what stands above its first
 *  turn ("Load earlier turns") stays on screen while the turns under it format. */
export const THE_TOP = "top";

/** The reader's line: what the viewport shows under its middle, or the top for a reader there. A
 *  point between two turns walks down to the turn below, as far as a quarter of the viewport. */
export function lineAt(element: HTMLElement): HeldLine | typeof THE_TOP | null {
  if (element.scrollTop <= 0) return THE_TOP;
  const rect = element.getBoundingClientRect();
  const x = rect.left + rect.width / 2;
  for (let offset = rect.height / 2; offset <= rect.height * 0.75; offset += PROBE_STEP_PX) {
    const at = document.elementFromPoint(x, rect.top + offset);
    const line = at === null ? null : lineThrough(element, at);
    if (line !== null) return line;
  }
  return null;
}

/** What the reading line climbs to from the element under it, the nearest inside its turn: a
 *  paragraph, a list item, a code block or a held reasoning part's block (`ReasoningBody`). */
const READING_BLOCKS = "p, li, pre, [data-markdown-held]";

/** The block at the reader's reading line, a third of the way down the viewport, with each of its
 *  ancestors up to its turn as `lineThrough` holds them. A point between two turns walks down to
 *  the turn below, and a point in a turn but in none of its blocks, as the gap between two
 *  paragraphs, walks down to the next block of that turn; a turn with no block there is held
 *  itself. */
export function readingLineAt(element: HTMLElement): HeldLine | null {
  const rect = element.getBoundingClientRect();
  const x = rect.left + rect.width / 2;
  let landed: Element | null = null;
  for (let step = 0; step <= PROBE_STEPS; step += 1) {
    const at = document.elementFromPoint(x, rect.top + rect.height / 3 + step * PROBE_STEP_PX);
    const turn = at?.closest(TURN_SELECTOR) ?? null;
    if (at === null || turn === null || !element.contains(turn)) {
      if (landed === null) continue;
      break;
    }
    if (landed !== null && turn !== landed) break;
    landed = turn;
    const block = at.closest(READING_BLOCKS);
    if (block !== null && turn.contains(block)) return lineThrough(element, block);
  }
  return landed === null ? null : lineThrough(element, landed);
}

/** The line a hold keeps: the block at the reading line while a turn swaps from its held form
 *  (`swap`), else what the viewport shows under its middle; the top for a reader there. */
export function lineToHold(element: HTMLElement, swap: boolean): HeldLine | typeof THE_TOP | null {
  if (!swap || element.scrollTop <= 0) return lineAt(element);
  return readingLineAt(element);
}

/**
 * Moves the box so that `kept`, the first of `line`'s elements still on the page, stands where the
 * line holds it, and answers the line as it stands then. What grew inside an ancestor above the
 * kept element stays where it now stands, should the kept element go and that ancestor be held in
 * its place. A move the scroll range cut short leaves the kept element off its place: the line is
 * still where the reader had it, and each element is held where the whole move would have put it.
 */
export function holdLineIn(element: HTMLElement, line: HeldLine, kept: HeldLine[number]): HeldLine {
  moveTheBox(
    element,
    kept.element.getBoundingClientRect().top - element.getBoundingClientRect().top - kept.top
  );
  const short =
    kept.element.getBoundingClientRect().top - element.getBoundingClientRect().top - kept.top;
  return measuredLine(
    element,
    line.map(({ element: on }) => on)
  ).map(({ element: on, top }) => ({ element: on, top: top - short }));
}
