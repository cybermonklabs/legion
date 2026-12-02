/**
 * The swipe between the Inbox's items on a phone (`PhoneReadingView`): on a touch screen, a
 * horizontal swipe across the opened item opens the item beside it, as the strip's Previous and
 * Next do - a swipe to the left opens the next item, a swipe to the right the previous one
 * (INFRA-6758's owner, 2026-12-01 17:37Z: "You can't swipe between items in the inbox").
 *
 * The rule, whole: one finger, which lands outside every block inside the item that pans
 * sideways in itself, and whose travel from where it landed to where it lifted is at least
 * `SWIPE_TRAVEL` px across and at least `SWIPE_SLOPE` times as far across as up or down.
 * Nothing else steps: a scroll down, however far the thumb's arc carries it sideways on the
 * way; a drag shorter than the travel; a gesture a second finger joined; a pan inside a code
 * block, a table or the board; and any pointer that is not a finger, which sends no touch at
 * all.
 *
 * Every listener is passive and none calls `preventDefault`, so the browser scrolls under the
 * finger as it always did: the item scrolls down, and a code block, a table or the board keeps
 * its own sideways pan (the layout rules' point 4, `web/src/AGENTS.md`). What the view takes
 * away is the sideways pan the browser would otherwise take for itself: the pane's scroller
 * wears `touch-action: pan-y pinch-zoom` (`PhoneReadingView`), since at 1022 px in a desktop
 * Chromium with touch a swipe to the right was read as the browser's own back gesture and
 * carried the reader out of the Inbox, and `overscroll-behavior-x: none` did not stop it
 * (dispatch://INFRA-6758/comment/97381ee6-f55a-4ab6-a83d-38ef3baaa775). A scroller no finger
 * pans sideways is no sideways block to this rule, however much it holds across, and
 * `pansSideways` stops before `item` as well: a pan of the item is the swipe itself.
 */
import { type RefObject, useEffect, useRef } from "react";

/** The ways out of the open item, in the order the list draws them: what the strip's Previous
 *  and Next press (`PhoneReadingView`'s `ReadingViewSteps`), and undefined where the open item
 *  has no item that side. */
export interface SwipeSteps {
  readonly next: (() => void) | undefined;
  readonly previous: (() => void) | undefined;
}

/** How far across the screen a finger travels before it is a swipe and not a tap that slipped:
 *  an eighth of a phone's 390 px screen. */
export const SWIPE_TRAVEL = 48;

/** How much farther across than up or down a swipe runs: twice, so the arc a thumb draws as it
 *  scrolls the item down - as much as 60 px across over 320 px down - is no swipe. */
export const SWIPE_SLOPE = 2;

/** Which item a finger's travel opens, in px across and down the screen, or none. */
export function swipeStep(across: number, down: number): "next" | "previous" | undefined {
  if (Math.abs(across) < SWIPE_TRAVEL || Math.abs(across) < SWIPE_SLOPE * Math.abs(down)) {
    return undefined;
  }
  return across < 0 ? "next" : "previous";
}

/** The blocks that may pan sideways inside their own box, which is what a finger that lands in
 *  one is doing: a code block, a data table and its scroller, and the board (the layout rules'
 *  point 4, `web/src/AGENTS.md`; `e2e/layout-measure.ts` reads the same list). The two roles are
 *  written unquoted, as CSS allows for an identifier: a quoted one reads as a page writing a
 *  table of its own (`components/one-definition.test.ts`), which this names rather than draws.
 */
const SIDEWAYS_BLOCKS = "pre, table, [role=table], [role=grid], [data-layout-scroll]";

/** Whether `element` holds more across than its box shows and a finger pans it to the rest: a
 *  block the browser takes no sideways pan on - the pane's scroller, which wears
 *  `touch-action: pan-y pinch-zoom` (`PhoneReadingView`) - pans nowhere under a finger,
 *  whatever it holds. */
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
 *  is no such block: a pan of the item is the swipe this reads, not a pan of a block in it. */
export function pansSideways(target: EventTarget | null, item: Element): boolean {
  let node = target instanceof Element ? target : null;
  while (node !== null && node !== item) {
    if (pansInItself(node)) return true;
    node = node.parentElement;
  }
  return false;
}

/** Captured and passive: the swipe is read wherever in the item the finger lands, even under a
 *  block that stops the event going up, and the browser never waits on this listener to scroll. */
const LISTENER = { capture: true, passive: true } as const;

/** Where a finger stands on the screen. */
interface Finger {
  readonly across: number;
  readonly down: number;
}

function fingerAt(touch: Touch | undefined): Finger | null {
  return touch === undefined ? null : { across: touch.clientX, down: touch.clientY };
}

/**
 * Reads swipes across `item` and steps through `steps()` - read at the lift, so a redraw between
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
    moved = fingerAt(event.touches[0]) ?? moved;
  };
  const onEnd = () => {
    const from = landed;
    const to = moved;
    forget();
    if (from === null || to === null) return;
    const step = swipeStep(to.across - from.across, to.down - from.down);
    if (step === undefined) return;
    const go = step === "next" ? steps().next : steps().previous;
    go?.();
  };
  item.addEventListener("touchstart", onStart, LISTENER);
  item.addEventListener("touchmove", onMove, LISTENER);
  item.addEventListener("touchend", onEnd, LISTENER);
  item.addEventListener("touchcancel", forget, LISTENER);
  return () => {
    item.removeEventListener("touchstart", onStart, LISTENER);
    item.removeEventListener("touchmove", onMove, LISTENER);
    item.removeEventListener("touchend", onEnd, LISTENER);
    item.removeEventListener("touchcancel", forget, LISTENER);
  };
}

/** Listens on `item` for the whole of the open item's life: the steps are held in a ref and read
 *  at the lift, so the listeners outlive every redraw of the item and a swipe under one is
 *  neither dropped nor pointed at the item that was open when the finger landed. */
export function useSwipeBetweenItems(item: RefObject<HTMLElement | null>, steps: SwipeSteps): void {
  const latest = useRef(steps);
  useEffect(() => {
    latest.current = steps;
  }, [steps]);
  useEffect(() => {
    const element = item.current;
    if (element === null) return;
    return swipeBetweenItems(element, () => latest.current);
  }, [item]);
}
