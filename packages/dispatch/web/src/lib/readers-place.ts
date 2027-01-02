import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";

import { AnchoringHold } from "./native-anchoring";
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

function scrollsItself(box: HTMLElement): boolean {
  const overflow = window.getComputedStyle(box).overflowY;
  return (overflow === "auto" || overflow === "scroll") && box.scrollHeight > box.clientHeight;
}

export function whatScrolls(element: HTMLElement): HTMLElement | null {
  for (let box = element.parentElement; box !== null; box = box.parentElement) {
    if (scrollsItself(box)) return box;
  }
  return null;
}

export function whatScrollsAt(element: HTMLElement): HTMLElement | null {
  return scrollsItself(element) ? element : whatScrolls(element);
}

export function whereTheReaderIs(scroller: HTMLElement | null): number {
  return scroller === null ? window.scrollY : scroller.scrollTop;
}

export function theBrowserPulledItBack(from: number, scroller: HTMLElement | null): boolean {
  const top = whereTheReaderIs(scroller);
  const { scrollHeight } = scroller ?? document.documentElement;
  return top < from && top >= scrollHeight - scrollportHeight(scroller) - 1;
}

function scrollOffset(within: HTMLElement): number {
  return whereTheReaderIs(whatScrolls(foldAnchor(within) as HTMLElement));
}

let thePageLeftBoxesAt = new WeakMap<HTMLElement, PageLeft>();
let thePageLeftTheWindowAt: PageLeft | undefined;
let pageScrollsRecorded = 0;

interface PageLeft {
  readonly across: number;
  readonly count: number;
  readonly top: number;
}

export function acrossTheBox(scroller: HTMLElement | null): number {
  return scroller === null ? window.scrollX : scroller.scrollLeft;
}

export function resetWhereThePageLeftIt(): void {
  thePageLeftBoxesAt = new WeakMap();
  thePageLeftTheWindowAt = undefined;
}

export function thePageLeftItThere(scroller: HTMLElement | null): boolean {
  return thePageLeftItThereSince(scroller, 0);
}

export function thePagesOwnScrollCount(): number {
  return pageScrollsRecorded;
}

export function thePageLeftItThereSince(scroller: HTMLElement | null, mark: number): boolean {
  const left = scroller === null ? thePageLeftTheWindowAt : thePageLeftBoxesAt.get(scroller);
  return (
    left !== undefined &&
    left.count > mark &&
    left.top === whereTheReaderIs(scroller) &&
    left.across === acrossTheBox(scroller)
  );
}

const pageScrollReaders = new Set<(scroller: HTMLElement | null) => void>();

export function watchPageScroll(read: (scroller: HTMLElement | null) => void): () => void {
  pageScrollReaders.add(read);
  return () => {
    pageScrollReaders.delete(read);
  };
}

export function thePageWillScroll(scroller: HTMLElement | null): void {
  for (const read of pageScrollReaders) read(scroller);
}

export function changeTheBoxRange(scroller: HTMLElement, change: () => void): void {
  const top = scroller.scrollTop;
  const across = scroller.scrollLeft;
  thePageWillScroll(scroller);
  change();
  if (scroller.scrollTop !== top || scroller.scrollLeft !== across) thePageLeftIt(scroller);
}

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

interface Placed {
  readonly count: number;
  readonly element: WeakRef<HTMLElement>;
  readonly scroller: HTMLElement | null;
}

let placedLast: Placed | undefined;

function moveToShow(element: HTMLElement, scroller: HTMLElement | null, moved: number): void {
  if (moved === 0) return;
  moveTheBox(scroller, moved);
  placedLast = { count: pageScrollsRecorded, element: new WeakRef(element), scroller };
}

export function moveTheScrollToShow(element: HTMLElement, moved: number): void {
  moveToShow(element, whatScrolls(element), moved);
}

export function thePageShowedPartOf(
  row: HTMLElement,
  scroller: HTMLElement | null,
  mark: number
): boolean {
  if (placedLast === undefined || placedLast.count <= mark || placedLast.scroller !== scroller) {
    return false;
  }
  return row.contains(placedLast.element.deref() ?? null);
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

export function watchSizesAround(
  element: HTMLElement,
  box: HTMLElement | null,
  resized: () => void
): () => void {
  if (typeof ResizeObserver === "undefined") return () => undefined;
  const sizes = new ResizeObserver(resized);
  for (let part = element.parentElement; part !== null && part !== box; part = part.parentElement) {
    sizes.observe(part);
  }
  return () => sizes.disconnect();
}

interface Standing {
  readonly keep: () => void;
  readonly standHere: () => void;
}

interface HeldTop {
  readonly box?: HTMLElement | null;
  readonly stays: () => boolean;
  readonly top?: number;
}

export function holdWhereItStands(
  element: HTMLElement,
  hold: AbortController,
  { box, stays, top = element.getBoundingClientRect().top }: HeldTop
): Standing {
  let stood = top;
  const scroller = () => (box === undefined ? whatScrolls(element) : box);
  const put = () => moveTheBox(scroller(), element.getBoundingClientRect().top - stood);
  const anchoring = new AnchoringHold();
  anchoring.hold(scroller() ?? document.documentElement);
  put();
  const keep = () => {
    if (hold.signal.aborted) return;
    if (stays()) put();
    else hold.abort();
  };
  const unwatch = watchSizesAround(element, scroller(), keep);
  hold.signal.addEventListener("abort", () => {
    unwatch();
    anchoring.release();
  });
  return {
    keep,
    standHere: () => {
      if (!hold.signal.aborted && stays()) stood = element.getBoundingClientRect().top;
    },
  };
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

export function placingRoom(element: HTMLElement): Pick<DOMRect, "bottom" | "top"> {
  const ports = boxesThatScroll(element).map(placingPort);
  return {
    bottom: Math.min(window.innerHeight, ...ports.map((port) => port.bottom)),
    top: Math.max(0, ...ports.map((port) => port.top)),
  };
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
    moveToShow(element, scroller, howFarIntoView(element, scroller, block));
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
  const gone = ({ block, under }: TheirPlace) =>
    !drawn.contains(block) ||
    drawn.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null ||
    block.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null ||
    (under !== null && (!under.isConnected || under.closest(`[${OUTLINE_HIDDEN_ATTR}]`) !== null));
  const check = () => {
    const offset = scrollOffset(drawn);
    const kept = place;
    if (
      kept === undefined ||
      gone(kept) ||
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
    if (kept === undefined || gone(kept)) {
      take();
      return;
    }
    if (scrollOffset(drawn) === left && Math.abs(whereItStands(drawn, kept) - kept.top) < 1) {
      return;
    }
    if (kept.edge === "bottom") {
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
