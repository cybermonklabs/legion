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

/** The panels that stand over a side of the page while they show (`useColumnSide`). */
const sides = new Set<HTMLElement>();

/** The measures of each column published on the document element, which a side panel's coming,
 *  going or resizing runs again. */
const pageMeasures = new Set<() => void>();

/**
 * While `active`, makes `ref`'s element a panel over a side of the page: a box fixed against the
 * window's left or right edge that the page does not make room for - the new issue page's
 * Details, at the window's right edge while it is open beside the page. The page's column
 * published on the document element (`useColumnEdges`) then ends that side at the panel's inner
 * edge, less the gutter the shell keeps between `<main>`'s content and a column beside it
 * (`shellMainInset`), so the floats placed against it cover none of the panel. A panel that spans
 * the window, as Details does on a phone, is a dialog over the page and takes no side away.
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
 * of the app, the shell's own beside `<main>` among them; or the column's own element, for the
 * floats it holds alone, over what the document element holds, as a drawer over the page does.
 * They are measured again whenever the box or the window changes size: a column beside it that
 * opens, closes, collapses or is resized changes its width, and so does a change of its own
 * padding, which is how the shell keeps it clear of a rail. Each property is written only when
 * its value changes, since a write restyles everything that inherits it, and the column's height
 * changes with every line of content it gains.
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
    let start = "";
    let end = "";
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
        for (const side of sides) {
          const panel = side.getBoundingClientRect();
          const atLeft = panel.left <= 1;
          const atRight = panel.right >= width - 1;
          if (panel.width === 0 || atLeft === atRight) continue;
          if (atRight) right = Math.min(right, panel.left - gutter);
          else left = Math.max(left, panel.right + gutter);
        }
      }
      const nextStart = `${left}px`;
      const nextEnd = `${width - right}px`;
      if (nextStart !== start) {
        start = nextStart;
        target.style.setProperty(COLUMN_START_PROPERTY, start);
      }
      if (nextEnd !== end) {
        end = nextEnd;
        target.style.setProperty(COLUMN_END_PROPERTY, end);
      }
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
      target.style.removeProperty(COLUMN_START_PROPERTY);
      target.style.removeProperty(COLUMN_END_PROPERTY);
    };
  }, [active, holder, ref]);
}
