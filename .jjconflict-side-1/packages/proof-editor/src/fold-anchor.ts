/** The attribute the outliner's folds put on each block they hide (`./outliner-folds.ts`), beside
 *  `hidden="until-found"`, which the browser draws as `content-visibility: hidden`
 *  (`./outliner.css`). */
export const OUTLINE_HIDDEN_ATTR = "data-outline-hidden";

const HIDDEN = `[${OUTLINE_HIDDEN_ATTR}]`;

/** `Range.START_TO_END` and `Range.END_TO_START`, which compare a range's end with another's
 *  start, and its start with the other's end; a test's DOM gives no global `Range`. */
const START_TO_END = 1;
const END_TO_START = 3;

/**
 * The element whose layout stands for `element` where folds hide it: the outermost
 * ancestor-or-self that carries `OUTLINE_HIDDEN_ATTR`, or `element` itself where none does.
 *
 * A reader of a box measures this element rather than `element`, for two reasons. A box read
 * inside hidden content makes the browser lay that content out for the read, which it skips
 * otherwise: one read for each block a fold hides, at each update, is a cost that grows with the
 * fold. And that box gives a wrong place: the hidden block is a box of no height where its fold
 * closes, and what it holds is laid out below it, over the visible blocks that follow the fold.
 * The hidden block stands where its fold closes, and the outermost one has no hidden ancestor, so
 * reading its box lays out nothing hidden.
 *
 * It reads no layout and no style: it walks the ancestors with `closest`.
 */
export function foldAnchor(element: Element): Element {
  let anchor = element;
  for (
    let hidden = element.closest(HIDDEN);
    hidden !== null;
    hidden = hidden.parentElement?.closest(HIDDEN) ?? null
  ) {
    anchor = hidden;
  }
  return anchor;
}

/**
 * The box of `range` in viewport coordinates, as `Range.getBoundingClientRect` gives it, except
 * that what a fold hides is measured at its fold (`foldAnchor`): each run of outermost hidden
 * blocks the range meets, siblings with nothing between them, stands at its first block's box,
 * where its fold closes, and only the words around those runs are measured as a range. So an end
 * inside a fold stands at that fold, as the selection bar's ends do, and no part of the read lays
 * out hidden content. A run takes the same few range operations however many blocks it holds.
 *
 * A part with no width and no height, such as a range across block boundaries alone gives, is
 * left out, and a range with no drawn part has an empty box.
 */
export function rangeBoxOutsideFolds(range: Range): DOMRect {
  const common = range.commonAncestorContainer;
  const element = common.nodeType === 1 ? (common as Element) : common.parentElement;
  if (element === null) return range.getBoundingClientRect();
  if (element.closest(HIDDEN) !== null) return foldAnchor(element).getBoundingClientRect();
  if (element.querySelector(HIDDEN) === null) return range.getBoundingClientRect();
  const boxes: DOMRect[] = [];
  const visible = element.ownerDocument.createRange();
  const run = element.ownerDocument.createRange();
  visible.setStart(range.startContainer, range.startOffset);
  const inRuns = new Set<Element>();
  for (const hidden of element.querySelectorAll(HIDDEN)) {
    if (inRuns.has(hidden) || hidden.parentElement?.closest(HIDDEN)) continue;
    let last = hidden;
    inRuns.add(hidden);
    for (let next = last.nextElementSibling; next?.hasAttribute(OUTLINE_HIDDEN_ATTR); ) {
      last = next;
      inRuns.add(next);
      next = next.nextElementSibling;
    }
    run.setStartBefore(hidden);
    run.setEndAfter(last);
    // The range meets the run where it ends after the run's start and starts before its end.
    if (
      range.compareBoundaryPoints(START_TO_END, run) <= 0 ||
      range.compareBoundaryPoints(END_TO_START, run) >= 0
    )
      continue;
    // A range that starts inside the run collapses here, onto the boundary before it.
    visible.setEndBefore(hidden);
    if (!visible.collapsed) boxes.push(visible.getBoundingClientRect());
    boxes.push(hidden.getBoundingClientRect());
    visible.setStartAfter(last);
  }
  // A range that ends inside the last run collapses here, onto its end.
  visible.setEnd(range.endContainer, range.endOffset);
  if (!visible.collapsed) boxes.push(visible.getBoundingClientRect());
  const drawn = boxes.filter((box) => box.width > 0 || box.height > 0);
  const Box = element.ownerDocument.defaultView?.DOMRect ?? DOMRect;
  if (drawn.length === 0) return new Box();
  const left = Math.min(...drawn.map((box) => box.left));
  const top = Math.min(...drawn.map((box) => box.top));
  const right = Math.max(...drawn.map((box) => box.right));
  const bottom = Math.max(...drawn.map((box) => box.bottom));
  return new Box(left, top, right - left, bottom - top);
}
