import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";

import {
  knowThePagesOwnScroll,
  theReaderIsScrolling,
  watchTheReadersScroll,
} from "./readers-scroll";

interface ReadersBlock {
  readonly index: number;
  readonly top: number;
}

export function scrollportTop(scroller: HTMLElement | null): number {
  return scroller === null ? 0 : scroller.getBoundingClientRect().top + scroller.clientTop;
}

export function scrollportHeight(scroller: HTMLElement | null): number {
  return scroller === null ? document.documentElement.clientHeight : scroller.clientHeight;
}

function firstBlockOnScreen(drawn: HTMLElement, edge: number): number | undefined {
  const blocks = drawn.children;
  let low = 0;
  let high = blocks.length - 1;
  let found: number | undefined;
  while (low <= high) {
    const middle = (low + high) >> 1;
    if (foldAnchor(blocks[middle]).getBoundingClientRect().bottom > edge) {
      found = middle;
      high = middle - 1;
    } else {
      low = middle + 1;
    }
  }
  while (found !== undefined && blocks[found]?.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) found++;
  return found !== undefined && found < blocks.length ? found : undefined;
}

function readersBlock(drawn: HTMLElement | null): ReadersBlock | undefined {
  if (drawn === null) {
    return undefined;
  }
  const edge = scrollportTop(whatScrolls(drawn));
  const index = firstBlockOnScreen(drawn, edge);
  if (index === undefined) {
    return undefined;
  }
  const top = drawn.children[index].getBoundingClientRect().top - edge;
  return index === 0 && top >= 0 ? undefined : { index, top };
}

export function whatScrolls(element: HTMLElement): HTMLElement | null {
  for (let box = element.parentElement; box !== null; box = box.parentElement) {
    const overflow = window.getComputedStyle(box).overflowY;
    if ((overflow === "auto" || overflow === "scroll") && box.scrollHeight > box.clientHeight) {
      return box;
    }
  }
  return null;
}

export function whereTheReaderIs(scroller: HTMLElement | null): number {
  return scroller === null ? window.scrollY : scroller.scrollTop;
}

function scrollOffset(within: HTMLElement): number {
  return whereTheReaderIs(whatScrolls(foldAnchor(within) as HTMLElement));
}

let thePageLeftBoxesAt = new WeakMap<HTMLElement, PageLeft>();
let thePageLeftTheWindowAt: PageLeft | undefined;
/** How many scrolls the page's own place-keeping has recorded since the page loaded
 *  (`thePageLeftIt`): never reset, so a mark taken from it stays below every later record. */
let pageScrollsRecorded = 0;

/** Where the page's own place-keeping left one box, or the page itself: `top` down it, as a
 *  watch of the reader's place reads it (`whereTheReaderIs`), `across` it, and the count of the
 *  page's scrolls that record was written at (`pageScrollsRecorded`). */
interface PageLeft {
  readonly across: number;
  readonly count: number;
  readonly top: number;
}

/** How far across `scroller` - the page itself where null - stands: the other half of where a
 *  box stands, beside how far down it the reader is (`whereTheReaderIs`). */
export function acrossTheBox(scroller: HTMLElement | null): number {
  return scroller === null ? window.scrollX : scroller.scrollLeft;
}

export function resetWhereThePageLeftIt(): void {
  thePageLeftBoxesAt = new WeakMap();
  thePageLeftTheWindowAt = undefined;
}

/** Whether the page's own place-keeping is what left `scroller` - the page itself where null -
 *  standing where it stands now, down it and across it. A box the page moved and somebody else
 *  then moved stands somewhere else, and reads false. */
export function thePageLeftItThere(scroller: HTMLElement | null): boolean {
  return thePageLeftItThereSince(scroller, 0);
}

/** How many scrolls the page's own place-keeping has recorded so far: a mark a reader of the
 *  record keeps, so that a later read takes only a scroll recorded after it
 *  (`thePageLeftItThereSince`). */
export function thePagesOwnScrollCount(): number {
  return pageScrollsRecorded;
}

/** Whether a scroll of the page's own place-keeping recorded after `mark`
 *  (`thePagesOwnScrollCount`) left `scroller` - the page itself where null - standing where it
 *  stands now, both down it and across it. It answers a watch that saw the box move since it
 *  took the mark, and asks whether the page made that move: a record from before the mark was
 *  there already, so a reader who scrolls back to where the page once put a list is still the
 *  one who moved, and so is a reader who scrolls across a box the page left on the same line. */
export function thePageLeftItThereSince(scroller: HTMLElement | null, mark: number): boolean {
  const left = scroller === null ? thePageLeftTheWindowAt : thePageLeftBoxesAt.get(scroller);
  return (
    left !== undefined &&
    left.count > mark &&
    left.top === whereTheReaderIs(scroller) &&
    left.across === acrossTheBox(scroller)
  );
}

/** Sight readers at the boundaries of page-owned scrolls. Reading before preserves preceding
 *  reader movement; reading after the endpoint is recorded permits visibility recovery. */
const pageScrollReaders = new Set<(scroller: HTMLElement | null) => void>();

/** Watches immediately before page scrolls and after their achieved positions are recorded,
 *  until the returned dispose runs. Readers must observe without moving focus or scrolling. */
export function watchPageScroll(read: (scroller: HTMLElement | null) => void): () => void {
  pageScrollReaders.add(read);
  return () => {
    pageScrollReaders.delete(read);
  };
}

/** Announces a page-owned scroll before either axis changes. Shared writers do this themselves;
 *  callers whose editor or scroll-range change moves a box announce it before that operation. */
export function thePageWillScroll(scroller: HTMLElement | null): void {
  for (const read of pageScrollReaders) read(scroller);
}

/** Runs `change`, a page-owned change of `scroller`'s scroll range - a padding, a floor or a
 *  height cap the box may clamp its offsets to - inside the boundaries of a page scroll: sight is
 *  read before it, and an offset it moved on either axis is recorded as the page's at once, before
 *  any nested correction reads sight again. */
export function changeTheBoxRange(scroller: HTMLElement, change: () => void): void {
  const top = scroller.scrollTop;
  const across = scroller.scrollLeft;
  thePageWillScroll(scroller);
  change();
  if (scroller.scrollTop !== top || scroller.scrollLeft !== across) thePageLeftIt(scroller);
}

// The table of the reader's inputs tells the page's own scroll from a held press's by this record
// (`thePageMovedIt`, `readers-scroll.ts`).
knowThePagesOwnScroll(thePageLeftItThereSince, thePagesOwnScrollCount);

export function thePageLeftIt(scroller: HTMLElement | null): void {
  pageScrollsRecorded += 1;
  const left: PageLeft = {
    across: acrossTheBox(scroller),
    count: pageScrollsRecorded,
    top: whereTheReaderIs(scroller),
  };
  if (scroller === null) {
    thePageLeftTheWindowAt = left;
  } else {
    thePageLeftBoxesAt.set(scroller, left);
  }
  for (const read of pageScrollReaders) read(scroller);
}

/** Scrolls `scroller` itself - the page where null - by `moved` pixels, recording where that
 *  left it as the page's own doing (above). It is `moveTheScroll` for a caller that names the
 *  box rather than what it is holding still in it: the Inbox's reading column is one box drawn
 *  in one place, and its placement writes it while the document in it is still drawing - the
 *  section it was opened at put back at the top on every pass, and the start of the column
 *  written for an approval request - so that writing is the page holding the reader's place,
 *  and every landing correction watching the same column reads it as such rather than as the
 *  reader taking the column over (`refocus-when-settled.ts`). It can also move the box `across`
 *  pixels, where a landing brings a control the box's side cuts into view (`focus-place.ts`'s
 *  `scrollAcross`). A move across moves no place a keeper holds - a reader's place is how far
 *  down the box they are (`whereTheReaderIs`) - but the record keeps where it left the box across
 *  too, so every watch that reads the record tells the page's sideways move from the reader's
 *  (`thePageMovedIt`, `readers-scroll.ts`), and the scroll it makes is told as the
 *  page's own like any other here. */
export function moveTheBox(scroller: HTMLElement | null, moved: number, across = 0): void {
  if (moved === 0 && across === 0) {
    return;
  }
  thePageWillScroll(scroller);
  if (scroller === null) {
    window.scrollBy(across, moved);
  } else {
    if (moved !== 0) {
      scroller.scrollTop += moved;
    }
    if (across !== 0) {
      scroller.scrollLeft += across;
    }
  }
  thePageLeftIt(scroller);
}

export function moveTheScroll(within: HTMLElement, moved: number): void {
  moveTheBox(whatScrolls(within), moved);
}

export function putTheBoxAt(scroller: HTMLElement | null, top: number): void {
  if (top === whereTheReaderIs(scroller)) {
    return;
  }
  thePageWillScroll(scroller);
  if (scroller === null) {
    window.scrollTo({ top });
  } else {
    scroller.scrollTo({ top });
  }
  thePageLeftIt(scroller);
}

function placingPort(scroller: HTMLElement | null): Pick<DOMRect, "bottom" | "top"> {
  const style = window.getComputedStyle(scroller ?? document.documentElement);
  const top = scrollportTop(scroller);
  return {
    bottom: top + scrollportHeight(scroller) - (Number.parseFloat(style.scrollPaddingBottom) || 0),
    top: top + (Number.parseFloat(style.scrollPaddingTop) || 0),
  };
}

function placingBox(element: HTMLElement): Pick<DOMRect, "bottom" | "top"> {
  const style = window.getComputedStyle(element);
  const box = element.getBoundingClientRect();
  return {
    bottom: box.bottom + (Number.parseFloat(style.scrollMarginBottom) || 0),
    top: box.top - (Number.parseFloat(style.scrollMarginTop) || 0),
  };
}

export function nearestScroll(
  at: Pick<DOMRect, "bottom" | "top">,
  view: Pick<DOMRect, "bottom" | "top">
): number {
  const above = at.top < view.top;
  const below = at.bottom > view.bottom;
  if (above === below) {
    return 0;
  }
  const fits = at.bottom - at.top <= view.bottom - view.top;
  return above === fits ? at.top - view.top : at.bottom - view.bottom;
}

function howFarIntoView(
  element: HTMLElement,
  scroller: HTMLElement | null,
  block: ScrollLogicalPosition
): number {
  const port = placingPort(scroller);
  const box = placingBox(element);
  switch (block) {
    case "start":
      return box.top - port.top;
    case "end":
      return box.bottom - port.bottom;
    case "center":
      return (box.top + box.bottom) / 2 - (port.top + port.bottom) / 2;
    default:
      return nearestScroll(box, port);
  }
}

function boxesThatScroll(element: HTMLElement): (HTMLElement | null)[] {
  const boxes: (HTMLElement | null)[] = [];
  if (window.getComputedStyle(element).position === "fixed") {
    return boxes;
  }
  for (let box = element.parentElement; box !== null; box = box.parentElement) {
    const style = window.getComputedStyle(box);
    if (
      style.overflowY !== "visible" &&
      style.overflowY !== "clip" &&
      box.scrollHeight > box.clientHeight
    ) {
      boxes.push(box);
    }
    if (style.position === "fixed") {
      return boxes;
    }
  }
  boxes.push(null);
  return boxes;
}

export function placeInView(
  element: HTMLElement,
  options?: { readonly block?: ScrollLogicalPosition }
): void {
  if (element.getClientRects().length === 0) {
    return;
  }
  const block = options?.block ?? "start";
  for (const scroller of boxesThatScroll(element)) {
    moveTheBox(scroller, howFarIntoView(element, scroller, block));
  }
}

interface TheirPlace {
  readonly block: Element;
  readonly edge: "bottom" | "top";
  readonly under: Element | null;
  readonly top: number;
}

function whereItStands(drawn: HTMLElement, place: TheirPlace): number {
  const edge = scrollportTop(whatScrolls(drawn));
  if (place.under !== null) {
    return place.under.getBoundingClientRect().top - edge;
  }
  const box = place.block.getBoundingClientRect();
  return (place.edge === "top" ? box.top : box.bottom) - edge;
}

function contentUnder(element: HTMLElement, foot: number): Element | null {
  for (
    let node: Element | null = element;
    node !== null && node !== document.body;
    node = node.parentElement
  ) {
    for (let next = node.nextElementSibling; next !== null; next = next.nextElementSibling) {
      if (next.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) continue;
      const { position } = getComputedStyle(next);
      if (position === "absolute" || position === "fixed" || position === "sticky") continue;
      const box = next.getBoundingClientRect();
      if ((box.width > 0 || box.height > 0) && box.top >= foot - 1) return next;
    }
  }
  return null;
}

function theirPlace(drawn: HTMLElement): TheirPlace | undefined {
  if (drawn.closest(`[${OUTLINE_HIDDEN_ATTR}]`) || drawn.getClientRects().length === 0) {
    return undefined;
  }
  const where = readersBlock(drawn);
  if (where === undefined) {
    const edge = scrollportTop(whatScrolls(drawn));
    const foot = drawn.getBoundingClientRect().bottom;
    if (foot - edge > 0) {
      return undefined;
    }
    const under = contentUnder(drawn, foot);
    const top = (under === null ? foot : under.getBoundingClientRect().top) - edge;
    return { block: drawn, edge: "bottom", top, under };
  }
  const block = drawn.children[where.index];
  return block === undefined ? undefined : { block, edge: "top", top: where.top, under: null };
}

export function keepTheReadersPlace(drawn: HTMLElement): () => void {
  let place = theirPlace(drawn);
  let left = scrollOffset(drawn);
  const take = () => {
    place = theirPlace(drawn);
    left = scrollOffset(drawn);
  };
  const check = () => {
    const offset = scrollOffset(drawn);
    const kept = place;
    if (
      kept === undefined ||
      !drawn.contains(kept.block) ||
      drawn.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null ||
      kept.block.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null ||
      (kept.under !== null && kept.under.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null) ||
      (kept.under !== null && !kept.under.isConnected) ||
      offset !== left ||
      kept.block.getClientRects().length === 0
    ) {
      take();
      return;
    }
    if (theReaderIsScrolling()) {
      return;
    }
    const moved = whereItStands(drawn, kept) - kept.top;
    if (moved !== 0) {
      moveTheScroll(drawn, moved);
      left = scrollOffset(drawn);
    }
  };
  const scrolled = () => {
    const kept = place;
    if (
      kept === undefined ||
      !drawn.contains(kept.block) ||
      drawn.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null ||
      kept.block.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null ||
      kept.edge === "bottom"
    ) {
      take();
      return;
    }
    const box = whatScrolls(drawn);
    const edge = scrollportTop(box);
    const { bottom, top } = kept.block.getBoundingClientRect();
    if (bottom <= edge || top >= edge + scrollportHeight(box)) {
      take();
      return;
    }
    place = { block: kept.block, edge: "top", top: top - edge, under: null };
    left = scrollOffset(drawn);
  };
  const mutations = new MutationObserver(check);
  mutations.observe(document.body, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  const sizes = new ResizeObserver(check);
  sizes.observe(drawn);
  sizes.observe(document.body);
  const scroller = whatScrolls(foldAnchor(drawn) as HTMLElement);
  if (scroller !== null) {
    sizes.observe(scroller);
  }
  window.addEventListener("scroll", scrolled, { capture: true, passive: true });
  const releaseTheirScroll = watchTheReadersScroll((itScrolled) => {
    if (itScrolled) {
      take();
    } else {
      check();
    }
  });
  return () => {
    mutations.disconnect();
    sizes.disconnect();
    window.removeEventListener("scroll", scrolled, true);
    releaseTheirScroll();
  };
}
