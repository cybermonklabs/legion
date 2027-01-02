import { moveTheBox, nearestScroll } from "../../lib/readers-place";
import type { LivePlace } from "./live-views";

const TURN_ID_ATTRIBUTE = "data-message-id";
const DISPATCH_TURN_ATTRIBUTE = "data-dispatch-turn";
const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
const PROBE_INSET_PX = 1;
const PROBE_STEPS = 5;
const PROBE_STEP_PX = 8;

function drawnAt(element: HTMLElement, x: number, y: number): Element | undefined {
  const hit = document.elementFromPoint(x, y);
  if (hit !== null && element.contains(hit)) return hit;
  return [...element.querySelectorAll(TURN_SELECTOR)].find((turn) => {
    const { bottom, top } = turn.getBoundingClientRect();
    return top <= y && y < bottom;
  });
}

function probeDown<T>(
  element: HTMLElement,
  rect: DOMRect,
  from: number,
  to: number,
  found: (at: Element, y: number) => T | null
): T | null {
  const x = rect.left + rect.width / 2;
  for (let offset = from; offset <= to; offset += PROBE_STEP_PX) {
    const y = rect.top + offset;
    const at = drawnAt(element, x, y);
    const answer = at === undefined ? null : found(at, y);
    if (answer !== null) return answer;
  }
  return null;
}

function turnAt(element: HTMLElement, rect: DOMRect): HTMLElement | null {
  const to = PROBE_INSET_PX + PROBE_STEPS * PROBE_STEP_PX;
  return probeDown(element, rect, PROBE_INSET_PX, to, (at) => {
    const turn = at.closest<HTMLElement>(TURN_SELECTOR);
    return turn !== null && element.contains(turn) ? turn : null;
  });
}

function placeOf(turn: HTMLElement, top: number): LivePlace | null {
  const id = turn.getAttribute(TURN_ID_ATTRIBUTE);
  if (id === null) return null;
  const dispatchTurn = turn.getAttribute(DISPATCH_TURN_ATTRIBUTE);
  return dispatchTurn === null ? { id, top } : { dispatchTurn, id, top };
}

export function rememberTurn(element: HTMLElement): LivePlace | null {
  const rect = element.getBoundingClientRect();
  const turn = turnAt(element, rect) ?? element.querySelector<HTMLElement>(TURN_SELECTOR);
  return turn === null ? null : placeOf(turn, turn.getBoundingClientRect().top - rect.top);
}

export function placeShowing(element: HTMLElement, shown: HTMLElement): LivePlace | null {
  const turn = shown.closest<HTMLElement>(TURN_SELECTOR);
  if (turn === null || !element.contains(turn)) return null;
  const rect = element.getBoundingClientRect();
  const box = shown.getBoundingClientRect();
  const moved = nearestScroll(
    { bottom: Math.min(box.bottom, box.top + element.clientHeight), top: box.top },
    { bottom: rect.top + element.clientHeight, top: rect.top }
  );
  return placeOf(turn, turn.getBoundingClientRect().top - rect.top - moved);
}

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

function measuredLine(element: HTMLElement, line: readonly Element[]): HeldLine {
  const edge = element.getBoundingClientRect().top;
  return line
    .filter((on) => on.isConnected && element.contains(on))
    .map((on) => ({ element: on, top: on.getBoundingClientRect().top - edge }));
}

function blockAcross(under: Element, y: number): Element | null {
  let block = under;
  for (;;) {
    if ([...block.childNodes].some((node) => node instanceof Text && node.data.trim() !== "")) {
      return block;
    }
    const drawn = [...block.children]
      .map((child) => ({ box: child.getBoundingClientRect(), child }))
      .filter(({ box }) => box.height > 0);
    const across = drawn.find(({ box }) => box.top <= y && y < box.bottom);
    if (across === undefined) return drawn.some(({ box }) => box.bottom <= y) ? null : block;
    block = across.child;
  }
}

export const THE_TOP = "top";

export function lineAt(element: HTMLElement): HeldLine | typeof THE_TOP | null {
  if (element.scrollTop <= 0) return THE_TOP;
  const rect = element.getBoundingClientRect();
  let between: HeldLine | null = null;
  const line = probeDown(element, rect, rect.height / 2, rect.height * 0.75, (at, y) => {
    if (lineThrough(element, at) === null) return null;
    const block = blockAcross(at, y);
    if (block !== null) return lineThrough(element, block);
    between ??= lineThrough(element, at);
    return null;
  });
  return line ?? between;
}

function offsetOf(element: HTMLElement, kept: HeldLine[number]): number {
  return kept.element.getBoundingClientRect().top - element.getBoundingClientRect().top - kept.top;
}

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
