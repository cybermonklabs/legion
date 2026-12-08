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
 * The move listener is the one that is not passive: once the finger has travelled far enough
 * across for the gesture to be this one's - `SWIPE_READ` px, and `SWIPE_SLOPE` times as far
 * across as down, the rule the step itself reads - the move is taken from the browser with
 * `preventDefault`, so a sideways gesture never reaches its own history navigation. At 1022 px
 * in a desktop Chromium with touch a swipe to the right was read as the browser's back gesture
 * and carried the reader out of the Inbox; neither `overscroll-behavior-x: none` nor
 * `touch-action: pan-y pinch-zoom` stopped it where the item scrolled nowhere, since a scroller
 * that takes no pan is no part of the chain the browser reads
 * (dispatch://INFRA-6758/comment/97381ee6-f55a-4ab6-a83d-38ef3baaa775; the reading of
 * 2026-12-03, where the finger's chain held both rules and the gesture ran all the same).
 *
 * Nothing else is taken: a move the rule has not read as sideways is left to the browser, so
 * the item scrolls down under the finger as it always did; a finger that lands in a code block,
 * a table or the board is not read at all (`pansSideways`), so each keeps its own sideways pan
 * (the layout rules' point 4, `web/src/AGENTS.md`); and the pane's scroller keeps
 * `touch-action: pan-y pinch-zoom` (`PhoneReadingView`), which is what holds the gesture off
 * before the finger has travelled far enough to be read. A scroller no finger pans sideways is
 * no sideways block to this rule, however much it holds across, and `pansSideways` stops before
 * `item` as well: a pan of the item is the swipe itself.
 */
import { type RefObject, useEffect, useRef } from "react";

/** The ways out of the open item, in the order the list draws them: what the strip's Previous
 *  and Next press (`PhoneReadingView`'s `ReadingViewSteps`), and undefined where the open item
 *  has no item that side. */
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
 *  quarter of the travel a step needs, which is past a tap's own slop and short enough that
 *  the browser has not begun a gesture of its own. The slope is read with it, so a thumb
 *  scrolling the item down is never taken. */
export const SWIPE_READ = SWIPE_TRAVEL / 4;

/** Whether a finger's travel so far is this gesture's rather than the browser's: far enough
 *  across to be read, and farther across than down by the step's own slope. */
export function swipeTaken(across: number, down: number): boolean {
  return Math.abs(across) >= SWIPE_READ && Math.abs(across) >= SWIPE_SLOPE * Math.abs(down);
}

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

/** Captured: the swipe is read wherever in the item the finger lands, even under a block that
 *  stops the event going up. The start, the lift and a cancel are passive - they read and never
 *  take anything - and the move is not, since a move the rule reads as sideways is taken from
 *  the browser with `preventDefault` (the header says why). */
const LISTENER = { capture: true, passive: true } as const;
const MOVE_LISTENER = { capture: true, passive: false } as const;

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
    const at = fingerAt(event.touches[0]) ?? moved;
    moved = at;
    // The gesture is this one's from here on, so the browser takes no history navigation from
    // it. A move it has already read as a scroll down is left alone (`swipeTaken`), and a move
    // the browser will not give up is not cancelled (`cancelable`).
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
