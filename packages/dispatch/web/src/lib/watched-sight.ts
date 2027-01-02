import { thePageLeftItThereSince, thePagesOwnScrollCount } from "./readers-place";
import { clippingBoxes, inSight } from "./sight";

export interface Sight {
  readonly boxes: readonly Element[];
  readonly element: HTMLElement;
  scrolls: number[] | null;
  pageScrolls: number;
  seen: boolean;
}

function saveScrolls(watched: Sight): void {
  const scrolls: number[] = watched.scrolls ?? [];
  scrolls[0] = window.scrollX;
  // Not the reader's place: a snapshot the next read compares to tell that a scroll moved.
  scrolls[1] = window.scrollY;
  let at = 2;
  for (const box of watched.boxes) {
    scrolls[at] = box.scrollLeft;
    scrolls[at + 1] = box.scrollTop;
    at += 2;
  }
  watched.scrolls = scrolls;
  watched.pageScrolls = thePagesOwnScrollCount();
}

function stillAt(scrolls: readonly number[], boxes: readonly Element[]): boolean {
  // Not the reader's place: the offsets `saveScrolls` kept, compared to tell that a scroll moved.
  if (window.scrollX !== scrolls[0] || window.scrollY !== scrolls[1]) return false;
  let at = 2;
  for (const box of boxes) {
    if (box.scrollLeft !== scrolls[at] || box.scrollTop !== scrolls[at + 1]) return false;
    at += 2;
  }
  return true;
}

function movedByThePage(scrolls: readonly number[], watched: Sight): boolean {
  const mark = watched.pageScrolls;
  // Not the reader's place: the offsets `saveScrolls` kept, compared to tell that a scroll moved.
  const windowMoved = window.scrollX !== scrolls[0] || window.scrollY !== scrolls[1];
  if (windowMoved && !thePageLeftItThereSince(null, mark)) return false;
  let at = 2;
  for (const box of watched.boxes) {
    const moved = box.scrollLeft !== scrolls[at] || box.scrollTop !== scrolls[at + 1];
    if (moved && !(box instanceof HTMLElement && thePageLeftItThereSince(box, mark))) return false;
    at += 2;
  }
  return true;
}

export function readSight(watched: Sight): void {
  const { scrolls } = watched;
  if (
    inSight(watched.element, watched.boxes) ||
    (scrolls !== null && stillAt(scrolls, watched.boxes))
  ) {
    saveScrolls(watched);
    watched.seen = true;
    return;
  }
  if (scrolls === null) {
    watched.seen = true;
    return;
  }
  if (watched.seen && movedByThePage(scrolls, watched)) {
    saveScrolls(watched);
    return;
  }
  watched.seen = false;
}

export function sightOfFocused(element: HTMLElement): Sight {
  const sight: Sight = {
    boxes: clippingBoxes(element),
    element,
    pageScrolls: 0,
    scrolls: null,
    seen: true,
  };
  readSight(sight);
  return sight;
}
