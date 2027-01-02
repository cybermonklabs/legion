import { focusNoScroll } from "./focusable";
import { moveTheBox, placeInView } from "./readers-place";
import {
  aboveFoot,
  belowHead,
  boxOf,
  clippingBoxes,
  type Edges,
  inSightNow,
  liesWithin,
  meets,
  roomIn,
  scrollportOf,
  sightOf,
  viewport,
} from "./sight";

function land(element: HTMLElement, show: () => void): boolean {
  if (!focusNoScroll(element)) return false;
  show();
  queueMicrotask(() => {
    if (document.activeElement === element) show();
  });
  return true;
}

function showWhole(element: HTMLElement, clips: Map<Element, boolean>, onlyCut: boolean): void {
  const boxes = clippingBoxes(element, clips);
  const sight = sightOf(boxes);
  const drawn = boxOf(element);
  if (liesWithin(drawn, sight) || (onlyCut && !meets(drawn, sight))) return;
  placeInView(element, { block: "nearest" });
  for (const box of [...boxes, null]) {
    scrollAcross(box, boxOf(element), box === null ? viewport() : scrollportOf(box));
  }
}

export function landFirstInSight(candidates: readonly HTMLElement[]): HTMLElement | null {
  const clips = new Map<Element, boolean>();
  return (
    candidates.find(
      (candidate) =>
        inSightNow(candidate, clips) && land(candidate, () => showWhole(candidate, clips, true))
    ) ?? null
  );
}

export function landWhole(element: HTMLElement): boolean {
  const clips = new Map<Element, boolean>();
  return land(element, () => showWhole(element, clips, false));
}

export function scrollToNearest(
  element: Element,
  head: Element | null = null,
  origin?: { readonly box: HTMLElement; readonly top: number },
  over: Element | null = null,
  foot: Element | null = null
): void {
  const boxes = clippingBoxes(element);
  const headBox = head === null ? undefined : boxes.find((box) => box.contains(head));
  for (const box of boxes) {
    const drawn = boxOf(element);
    const sight = aboveFoot(
      belowHead(scrollportOf(box), box === headBox ? head : null),
      foot,
      drawn
    );
    const from = box === origin?.box ? origin.top - box.scrollTop : 0;
    scrollNearestIn(box, drawn, sight, from, roomIn(box, sight));
  }
  const drawn = boxOf(element);
  scrollNearestIn(
    null,
    drawn,
    aboveFoot(
      belowHead(belowHead(viewport(), headBox === undefined ? head : null), over),
      foot,
      drawn
    )
  );
}

export function landNearest(
  element: HTMLElement,
  head: Element | null = null,
  origin?: { readonly box: HTMLElement; readonly top: number },
  over: Element | null = null,
  foot: Element | null = null
): boolean {
  let firstOrigin = origin;
  return land(element, () => {
    scrollToNearest(element, head, firstOrigin, over, foot);
    firstOrigin = undefined;
  });
}

function scrollNearestIn(
  scroller: HTMLElement | null,
  drawn: Edges,
  sight: Edges,
  from = 0,
  room = sight
): void {
  const fits =
    Math.ceil(drawn.bottom - sight.bottom) <= from && from <= Math.floor(drawn.top - sight.top);
  const top = fits ? from : nearestDelta(drawn.top, drawn.bottom, room.top, room.bottom, from);
  moveTheBox(scroller, top, acrossBy(drawn, sight));
}

function scrollAcross(scroller: HTMLElement | null, drawn: Edges, sight: Edges): void {
  moveTheBox(scroller, 0, acrossBy(drawn, sight));
}

function acrossBy(drawn: Edges, sight: Edges): number {
  return nearestDelta(drawn.left, drawn.right, sight.left, sight.right);
}

function nearestDelta(start: number, end: number, low: number, high: number, from = 0): number {
  const min = Math.ceil(end - high);
  const max = Math.floor(start - low);
  if (min <= max) return Math.max(min, Math.min(from, max));
  if (start < low && end > high) return 0;
  return Math.abs(from - min) <= Math.abs(from - max) ? min : max;
}
