import { type ReactNode, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import { pageChrome } from "./page-structure";
import { useRowPainting } from "./page-style-flags";
import { STATE_LINES } from "./page-words";
import { ROW_PAINT_PENDING_ATTRIBUTE, type RowPaint } from "./row-paint";

/** A row near an address landing is laid out before its place is read (`layoutLandingRows`). */
export const LAID_OUT_ATTRIBUTE = "data-row-laid-out";

/** The browser can begin laying out skipped rows before they enter the viewport. Keep three
 *  screens on each side of the named row at their real height before its place is read. */
const LANDING_SCREENS = 3;

/** Marks `row`, and the rows on each side of it up to `LANDING_SCREENS` screens of their own
 *  height, to be laid out at that height (`LAID_OUT_ATTRIBUTE`), and answers the rows it marked;
 *  a row `previous` holds carries the mark already. */
export function layoutLandingRows(row: Element, previous: ReadonlySet<Element>): Set<Element> {
  const laidOut = new Set([row]);
  if (!previous.has(row)) row.setAttribute(LAID_OUT_ATTRIBUTE, "");
  const reach = LANDING_SCREENS * window.innerHeight;
  for (const direction of ["previousElementSibling", "nextElementSibling"] as const) {
    let next = row[direction];
    let height = 0;
    let batch = 1;
    while (next !== null && height < reach) {
      const taken: Element[] = [];
      for (let count = 0; next !== null && count < batch; count += 1) {
        const element: Element = next;
        next = element[direction];
        laidOut.add(element);
        if (!previous.has(element)) element.setAttribute(LAID_OUT_ATTRIBUTE, "");
        taken.push(element);
      }
      // One layout per batch, not one per row. Doubling bounds the number of layouts while
      // avoiding the cost of laying out screens' worth of long rows counted as 36 px each.
      for (const element of taken) height += element.getBoundingClientRect().height;
      if (height === 0) break; // No layout, as in a DOM-only renderer.
      batch *= 2;
    }
  }
  return laidOut;
}

/** The acknowledgment reserves space after the rows. Its fixed text follows that space by a
 *  transform, which moves it without a layout shift. `measure` reads where that space stands and
 *  answers the write that moves the text there, so a slice's batch reads all its geometry before
 *  it writes any (`IssueTree.tsx`'s placing around the slices). */
export function useDrawingRows(
  tree: RefObject<HTMLElement | null>,
  pending: boolean,
  paint: RowPaint
): { readonly acknowledgment: ReactNode; readonly measure: () => () => void } {
  useRowPainting(tree, pending);
  const anchor = useRef<HTMLDivElement | null>(null);
  const line = useRef<HTMLParagraphElement | null>(null);
  const measure = useCallback((): (() => void) => {
    const space = anchor.current;
    const text = line.current;
    if (space === null || text === null) return writeNothing;
    const box = space.getBoundingClientRect();
    const width = `${box.width}px`;
    const transform = `translate(${box.left}px, ${box.top}px)`;
    return () => {
      if (text.style.width !== width) text.style.width = width;
      if (text.style.transform !== transform) text.style.transform = transform;
    };
  }, []);
  const place = useCallback(() => measure()(), [measure]);
  // The batch's held placing owns publication geometry. Other commits place the line after the
  // tree's landing correction; observers also follow later changes, such as a font or picture.
  useLayoutEffect(() => {
    if (!paint.placesAfterPublication) place();
  });
  useLayoutEffect(() => {
    if (!pending) return;
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(place);
    if (tree.current !== null) sizes?.observe(tree.current);
    sizes?.observe(document.body);
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, { capture: true, passive: true });
    return () => {
      sizes?.disconnect();
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [pending, place, tree]);
  const acknowledgment = !pending ? null : (
    <div className="invisible h-7 shrink-0 [overflow-anchor:none]" ref={anchor}>
      <p
        className="visible fixed top-0 left-0 py-1 text-sm"
        {...{ [ROW_PAINT_PENDING_ATTRIBUTE]: "" }}
        ref={line}
        role="status"
        {...pageChrome}
      >
        {STATE_LINES.rows_drawing}
      </p>
    </div>
  );
  return { acknowledgment, measure };
}

/** The write of a pending line that is not drawn: none. */
function writeNothing(): void {}
