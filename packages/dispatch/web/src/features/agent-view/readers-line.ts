import { type HeldLine, lineInTheMiddle, probeDown } from "../doc/held-line";
import type { LivePlace } from "./live-views";

const TURN_ID_ATTRIBUTE = "data-message-id";
const DISPATCH_TURN_ATTRIBUTE = "data-dispatch-turn";
export const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
const PROBE_INSET_PX = 1;
const PROBE_STEPS = 5;
const PROBE_STEP_PX = 8;

function turnAt(element: HTMLElement, rect: DOMRect): HTMLElement | null {
  const to = PROBE_INSET_PX + PROBE_STEPS * PROBE_STEP_PX;
  return probeDown(element, TURN_SELECTOR, rect, PROBE_INSET_PX, to, (at) => {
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

export const THE_TOP = "top";

export function lineAt(element: HTMLElement): HeldLine | typeof THE_TOP | null {
  return element.scrollTop <= 0 ? THE_TOP : lineInTheMiddle(element, TURN_SELECTOR);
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
