import { type RefObject, useLayoutEffect } from "react";

import { SHELL_MAIN_INSET_STEPS } from "../theme/shell-classes";

/**
 * The custom properties a column's edges are published under (`useColumnEdges`): how far in from
 * the window's left edge the column's content box starts, and how far in from the window's right
 * edge it ends, in pixels. A float's classes read them by these names, with a fallback for a float
 * that no column publishes them for.
 *
 * A fixed element is placed against the window whatever holds it, so a float knows nothing of
 * what stands beside the page: the shell's Navigation column, the margin column, the rails each
 * collapses to, which the shell keeps clear only with `<main>`'s own padding. Placed against these
 * properties, a float stands inside the column of the page it acts on, wherever the shell puts
 * that column, and covers none of the shell's controls.
 */
const COLUMN_START_PROPERTY = "--column-start";
const COLUMN_END_PROPERTY = "--column-end";

/**
 * The custom properties the page's region is published under, on the document element, measured
 * as the column's: the band of the window the page owns, its column widened on each side by the
 * gutter the shell keeps between `<main>`'s content and whatever stands beside it
 * (`shellMainInset`; a rail's inset is the rail and that gutter), and never past a panel over a
 * side of the window (`useColumnSide`). Where nothing stands beside the page its edges are the
 * window's, so a float kept a set distance from them - the status corner, the chord indicator -
 * stands where it would stand against the window, and moves only where something stands there.
 */
const PAGE_START_PROPERTY = "--page-start";
const PAGE_END_PROPERTY = "--page-end";

/** The panels that stand over a side of the window while they show (`useColumnSide`). */
const sides = new Set<HTMLElement>();

/** The measures of each column published on the document element, which a side panel's coming,
 *  going or resizing runs again. */
const pageMeasures = new Set<() => void>();

/**
 * While `active`, makes `ref`'s element a panel over a side of the window: a box fixed against the
 * window's left or right edge. The page's region published on the document element
 * (`useColumnEdges`) then ends that side at the panel's inner edge. Where the page makes no room
 * for the panel - the new issue page's Details, open beside the page - and the panel stands over
 * the page's content box, the page's column ends there too, less the gutter the shell keeps
 * between `<main>`'s content and a column beside it (`shellMainInset`), so the floats placed
 * against it cover none of the panel. A panel the page pads for - the issue page's icon rail -
 * leaves the column as the padding put it. A panel that spans the window, as Details does on a
 * phone, is a dialog over the page and takes no side away.
 */
export function useColumnSide(ref: RefObject<HTMLElement | null>, active: boolean): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!active || element === null) return;
    const remeasure = () => {
      for (const measure of pageMeasures) measure();
    };
    sides.add(element);
    const sizes = new ResizeObserver(remeasure);
    sizes.observe(element);
    remeasure();
    return () => {
      sizes.disconnect();
      sides.delete(element);
      remeasure();
    };
  }, [active, ref]);
}

/**
 * While `active`, publishes the edges of `ref`'s content box (`COLUMN_START_PROPERTY`,
 * `COLUMN_END_PROPERTY`) on the inline style of `holder`: the document element, for every float
 * of the app, the shell's own beside `<main>` among them, with the page's region
 * (`PAGE_START_PROPERTY`, `PAGE_END_PROPERTY`); or the column's own element, for the floats it
 * holds alone, over what the document element holds, as a drawer over the page does. They are
 * measured again whenever the box or the window changes size: a column beside it that opens,
 * closes, collapses or is resized changes its width, and so does a change of its own padding,
 * which is how the shell keeps it clear of a rail. Each property is written only when its value
 * changes, since a write restyles everything that inherits it, and the column's height changes
 * with every line of content it gains.
 */
export function useColumnEdges(
  ref: RefObject<HTMLElement | null>,
  active: boolean,
  holder: "document" | "column"
): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!active || element === null) return;
    const target = holder === "document" ? document.documentElement : element;
    const written = new Map<string, string>();
    const write = (property: string, pixels: number) => {
      const value = `${pixels}px`;
      if (written.get(property) === value) return;
      written.set(property, value);
      target.style.setProperty(property, value);
    };
    const measure = () => {
      const box = element.getBoundingClientRect();
      const style = getComputedStyle(element);
      // A fixed element's `right` is read from the right edge of the window less its scroll bar.
      const width = document.documentElement.clientWidth;
      let left = box.left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft);
      let right = box.right - parseFloat(style.borderRightWidth) - parseFloat(style.paddingRight);
      if (holder === "document") {
        // The gutter in pixels: Tailwind's spacing step is a quarter of the root's font size.
        const gutter =
          (SHELL_MAIN_INSET_STEPS *
            parseFloat(getComputedStyle(document.documentElement).fontSize)) /
          4;
        let pageLeft = Math.max(box.left, left - gutter);
        let pageRight = Math.min(box.right, right + gutter);
        for (const side of sides) {
          const panel = side.getBoundingClientRect();
          const atLeft = panel.left <= 1;
          const atRight = panel.right >= width - 1;
          if (panel.width === 0 || atLeft === atRight) continue;
          if (atRight) {
            pageRight = Math.min(pageRight, panel.left);
            if (panel.left < right) right = panel.left - gutter;
          } else {
            pageLeft = Math.max(pageLeft, panel.right);
            if (panel.right > left) left = panel.right + gutter;
          }
        }
        write(PAGE_START_PROPERTY, pageLeft);
        write(PAGE_END_PROPERTY, width - pageRight);
      }
      write(COLUMN_START_PROPERTY, left);
      write(COLUMN_END_PROPERTY, width - right);
    };
    const sizes = new ResizeObserver(measure);
    sizes.observe(element);
    window.addEventListener("resize", measure);
    if (holder === "document") pageMeasures.add(measure);
    measure();
    return () => {
      sizes.disconnect();
      window.removeEventListener("resize", measure);
      pageMeasures.delete(measure);
      for (const property of written.keys()) target.style.removeProperty(property);
    };
  }, [active, holder, ref]);
}
