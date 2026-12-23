/**
 * Where the reader is in the agent live view's transcript, read from the page with no state of its
 * own: the turn at the top of the viewport (the place the follow hook keeps, `rememberTurn`), the
 * line the reader reads under its middle (`lineAt`), holding that line in place (`holdTheLine`),
 * and the turns the transcript draws. `use-live-follow.ts` keeps what it reads from one commit to
 * the next; this file only reads the page, and moves the box with `moveTheBox`.
 */
import { moveTheBox } from "../doc/readers-place";
import type { LivePlace } from "./live-views";

const TURN_ID_ATTRIBUTE = "data-message-id";
const DISPATCH_TURN_ATTRIBUTE = "data-dispatch-turn";
const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
/** How far down from the point it starts at the probe below walks, and in what steps, while it
 *  lands on nothing a turn owns; the reader's place starts it just inside the viewport's top
 *  edge. */
const PROBE_INSET_PX = 1;
const PROBE_STEPS = 5;
const PROBE_STEP_PX = 8;

/**
 * What `found` answers for the first point down the middle of the viewport `rect`, from `from` px
 * under its top edge in small steps as far as `to`, that it answers anything for. A hit test
 * rather than a `getBoundingClientRect` scan over every turn, the choice
 * `features/shell/ViewportAnchor.tsx`'s `rowAtCenter` documents for the issue list and for the
 * same reason: this runs on every scroll event a scrolled-back reader makes, and a scan forces a
 * layout read per turn above them. A point that lands between two turns walks downward, so the
 * answer there is the turn below - the one being read into.
 */
function probeDown<T>(
  rect: DOMRect,
  from: number,
  to: number,
  found: (at: Element) => T | null
): T | null {
  const x = rect.left + rect.width / 2;
  for (let offset = from; offset <= to; offset += PROBE_STEP_PX) {
    const at = document.elementFromPoint(x, rect.top + offset);
    const answer = at === null ? null : found(at);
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

/**
 * The reader's line as `useLiveFollow`'s `holdLine` holds it: the element under it and each of
 * that element's ancestors up to its turn, nearest first, each with its offset from the viewport's
 * top edge. A swap replaces the element it happens in, so the hold keeps the nearest that is still
 * on the page.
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
function measuredLine(element: HTMLElement, line: readonly Element[]): HeldLine {
  const edge = element.getBoundingClientRect().top;
  return line
    .filter((on) => on.isConnected && element.contains(on))
    .map((on) => ({ element: on, top: on.getBoundingClientRect().top - edge }));
}

/** The line of a reader at the top of the thread: the top itself, so what stands above its first
 *  turn ("Load earlier turns") stays on screen while the turns under it format. */
export const THE_TOP = "top";

/** The reader's line: what the viewport shows under its middle, or the top for a reader there. A
 *  point between two turns walks down to the turn below, as far as a quarter of the viewport. */
export function lineAt(element: HTMLElement): HeldLine | typeof THE_TOP | null {
  if (element.scrollTop <= 0) return THE_TOP;
  const rect = element.getBoundingClientRect();
  return probeDown(rect, rect.height / 2, rect.height * 0.75, (at) => lineThrough(element, at));
}

/** How far the line's element `kept` stands below where the line holds it, in px. */
function offsetOf(element: HTMLElement, kept: HeldLine[number]): number {
  return kept.element.getBoundingClientRect().top - element.getBoundingClientRect().top - kept.top;
}

/**
 * Moves the box so that `kept`, the nearest of the line's elements still on the page, stands where
 * the line holds it, and answers the line as it stands then. What grew inside an ancestor above
 * the kept element stays where it now stands, should the kept element go and that ancestor be held
 * in its place. A move the scroll range cut short leaves the kept element off its place: the line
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
  return measuredLine(
    element,
    held.map(({ element: on }) => on)
  ).map(({ element: on, top }) => ({ element: on, top: top - short }));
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
