/**
 * The swipe between the Inbox's items in its phone layout, below the split width: on a touch
 * screen, a horizontal swipe across the opened item opens the item beside it, as the strip's
 * Previous and Next do - a swipe to the left opens the next item, a swipe to the right the
 * previous one. The Inbox reads it on the box it draws around the opened item
 * (`PHONE_ITEM_CLASS`).
 *
 * The rule, whole: one finger, which lands outside every block inside the item that pans
 * sideways in itself, and whose travel from where it landed to where it lifted is at least
 * `SWIPE_TRAVEL` px across and at least `SWIPE_SLOPE` times as far across as up or down.
 * Nothing else steps: a scroll down, however far the thumb's arc carries it sideways on the
 * way; a drag shorter than the travel; a gesture a second finger joined; a pan inside a code
 * block, a table or the board; and any pointer that is not a finger, which sends no touch at
 * all.
 *
 * The move listener is the one that is not passive: once the finger has travelled far enough
 * across for the gesture to be this one's - `SWIPE_READ` px, and `SWIPE_SLOPE` times as far
 * across as down - the move is taken from the browser with `preventDefault`, so a sideways
 * gesture never reaches the browser's own history navigation. In a desktop Chromium with touch
 * at 1022 px a swipe to the right was read as the browser's back gesture and carried the reader
 * out of the Inbox; neither `overscroll-behavior-x: none` nor `touch-action: pan-y pinch-zoom`
 * stopped it where the item scrolled nowhere, since a scroller that takes no pan is no part of
 * the chain the browser reads.
 *
 * Nothing else is taken: a move the rule has not read as sideways is left to the browser, so
 * the item scrolls down under the finger; a finger that lands in a code block, a table or the
 * board is not read at all (`pansSideways`), so each keeps its own sideways pan (the layout
 * rules' point 4, `web/src/AGENTS.md`); and the pane's scroller keeps
 * `touch-action: pan-y pinch-zoom` (`PHONE_ITEM_CLASS`), which holds the gesture off before the
 * finger has travelled far enough to be read.
 */
import { type RefObject, useEffect, useRef } from "react";

/** The ways out of the open item, in the order the list draws them: what the strip's Previous
 *  and Next press, and undefined where the open item has no item that side. */
export interface SwipeSteps {
  readonly next: ((event: Event) => void) | undefined;
  readonly previous: ((event: Event) => void) | undefined;
}

/** How far across the screen a finger travels before it is a swipe and not a tap that slipped:
 *  an eighth of a phone's 390 px screen. */
export const SWIPE_TRAVEL = 48;

/** How much farther across than up or down a swipe runs: twice, so the arc a thumb draws as it
 *  scrolls the item down - as much as 60 px across over 320 px down - is no swipe. */
export const SWIPE_SLOPE = 2;

/** How far across a finger must have travelled before the move is taken from the browser: a
 *  quarter of the travel a step needs, past a tap's own slop and short enough that the browser
 *  has not begun a gesture of its own. */
export const SWIPE_READ = SWIPE_TRAVEL / 4;

/** The box the Inbox draws around its phone layout's opened item, which the swipe is read on. Its
 *  pane's scroller (`inbox-pane-scroller`) takes no sideways pan and no sideways overscroll to
 *  the browser: the browser reads `touch-action` only up to the scroller that would take the pan,
 *  so the value stands on that scroller, and a value on this box alone left one swipe to the
 *  right making the browser's own back traversal in the full Chromium. A code block, a table or
 *  the board keeps its own sideways pan, since the chain from a finger inside one up to that
 *  block holds nothing of this. */
export const PHONE_ITEM_CLASS =
  "flex min-h-0 min-w-0 flex-1 flex-col [&_[data-testid=inbox-pane-scroller]]:overscroll-x-none [&_[data-testid=inbox-pane-scroller]]:[touch-action:pan-y_pinch-zoom]";

/** Whether a finger's travel so far is this gesture's rather than the browser's: far enough
 *  across to be read, and farther across than down by the step's own slope. */
function swipeTaken(across: number, down: number): boolean {
  return Math.abs(across) >= SWIPE_READ && Math.abs(across) >= SWIPE_SLOPE * Math.abs(down);
}

/** Which item a finger's travel opens, in px across and down the screen, or none. */
export function swipeStep(across: number, down: number): "next" | "previous" | undefined {
  if (Math.abs(across) < SWIPE_TRAVEL || Math.abs(across) < SWIPE_SLOPE * Math.abs(down)) {
    return undefined;
  }
  return across < 0 ? "next" : "previous";
}

/** The blocks that may pan sideways inside their own box: a code block, a data table and its
 *  scroller, and the board (the layout rules' point 4, `web/src/AGENTS.md`; `e2e/layout-measure.ts`
 *  reads the same list). The two roles are written unquoted, as CSS allows for an identifier: a
 *  quoted one reads as a page writing a table of its own (`components/one-definition.test.ts`),
 *  which this names rather than draws. */
const SIDEWAYS_BLOCKS = "pre, table, [role=table], [role=grid], [data-layout-scroll]";

/** Whether `element` holds more across than its box shows and a finger pans it to the rest: a
 *  block the browser takes no sideways pan on - the pane's scroller, under `PHONE_ITEM_CLASS` -
 *  pans nowhere under a finger, whatever it holds. */
function pansInItself(element: Element): boolean {
  if (element.scrollWidth - element.clientWidth <= 1) return false;
  const drawn = getComputedStyle(element);
  // A window that computes no value - a unit test's - reads as the property's own initial one.
  const touch = drawn.touchAction === "" ? "auto" : drawn.touchAction;
  const acrossByFinger =
    touch === "auto" || touch === "manipulation" || /pan-(x|left|right)/.test(touch);
  if (!acrossByFinger) return false;
  if (element.matches(SIDEWAYS_BLOCKS)) return true;
  return drawn.overflowX === "auto" || drawn.overflowX === "scroll";
}

/** Whether `target` lies in a block inside `item` that pans sideways in itself. The item itself
 *  is no such block: a pan of the item is the swipe this reads. */
export function pansSideways(target: EventTarget | null, item: Element): boolean {
  let node = target instanceof Element ? target : null;
  while (node !== null && node !== item) {
    if (pansInItself(node)) return true;
    node = node.parentElement;
  }
  return false;
}

/** Captured, so the swipe is read wherever in the item the finger lands, even under a block that
 *  stops the event going up. The start, the lift and a cancel only read; the move may take the
 *  gesture from the browser (the header says why). */
const LISTENER = { capture: true, passive: true } as const;
const MOVE_LISTENER = { capture: true, passive: false } as const;

interface Finger {
  readonly across: number;
  readonly down: number;
}

function fingerAt(touch: Touch | undefined): Finger | null {
  return touch === undefined ? null : { across: touch.clientX, down: touch.clientY };
}

/**
 * Reads swipes across `item` and steps through `steps()`, read at the lift so a redraw between
 * the finger landing and lifting does not take the gesture with it. Hands back what stops
 * listening.
 *
 * The travel is measured from the landing to the last move rather than to the touch's end: a
 * touch the browser ends with no point of its own - as Chromium's `Input.dispatchTouchEvent`
 * does - carries no place to read there.
 */
export function swipeBetweenItems(item: HTMLElement, steps: () => SwipeSteps): () => void {
  let landed: Finger | null = null;
  let moved: Finger | null = null;
  const forget = () => {
    landed = null;
    moved = null;
  };
  const onStart = (event: TouchEvent) => {
    landed =
      event.touches.length === 1 && !pansSideways(event.target, item)
        ? fingerAt(event.touches[0])
        : null;
    moved = landed;
  };
  const onMove = (event: TouchEvent) => {
    if (landed === null) return;
    // A second finger is a pinch or a hold, and neither steps.
    if (event.touches.length !== 1) {
      forget();
      return;
    }
    const at = fingerAt(event.touches[0]) ?? moved;
    moved = at;
    if (at !== null && swipeTaken(at.across - landed.across, at.down - landed.down)) {
      if (event.cancelable) event.preventDefault();
    }
  };
  const onEnd = (event: TouchEvent) => {
    const from = landed;
    const to = moved;
    forget();
    if (from === null || to === null) return;
    const step = swipeStep(to.across - from.across, to.down - from.down);
    if (step === undefined) return;
    const go = step === "next" ? steps().next : steps().previous;
    go?.(event);
  };
  item.addEventListener("touchstart", onStart, LISTENER);
  item.addEventListener("touchmove", onMove, MOVE_LISTENER);
  item.addEventListener("touchend", onEnd, LISTENER);
  item.addEventListener("touchcancel", forget, LISTENER);
  return () => {
    item.removeEventListener("touchstart", onStart, LISTENER);
    item.removeEventListener("touchmove", onMove, MOVE_LISTENER);
    item.removeEventListener("touchend", onEnd, LISTENER);
    item.removeEventListener("touchcancel", forget, LISTENER);
  };
}

/** Listens on the element `item` holds for as long as it holds it: the steps are kept in a ref
 *  and read at the lift, so a swipe under a redraw is neither dropped nor pointed at the item
 *  that was open when the finger landed. `item` is a state-held element rather than a ref, so the
 *  listeners follow the box as the phone layout mounts and unmounts it. */
export function useSwipeBetweenItems(item: HTMLElement | null, steps: SwipeSteps): void {
  const latest: RefObject<SwipeSteps> = useRef(steps);
  useEffect(() => {
    latest.current = steps;
  }, [steps]);
  useEffect(() => {
    if (item === null) return;
    return swipeBetweenItems(item, () => latest.current);
  }, [item]);
}
