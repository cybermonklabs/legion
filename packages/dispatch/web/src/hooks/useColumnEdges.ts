import { type RefObject, useLayoutEffect } from "react";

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
      const left = box.left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft);
      const right = box.right - parseFloat(style.borderRightWidth) - parseFloat(style.paddingRight);
      // A fixed element's `right` is read from the right edge of the window less its scroll bar.
      const nextStart = `${left}px`;
      const nextEnd = `${document.documentElement.clientWidth - right}px`;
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
    measure();
    return () => {
      sizes.disconnect();
      window.removeEventListener("resize", measure);
      target.style.removeProperty(COLUMN_START_PROPERTY);
      target.style.removeProperty(COLUMN_END_PROPERTY);
    };
  }, [active, holder, ref]);
}
