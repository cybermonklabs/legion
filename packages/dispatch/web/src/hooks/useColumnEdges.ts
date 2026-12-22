import { createContext, type RefObject, useContext, useLayoutEffect, useState } from "react";

import { SHELL_MAIN_INSET_STEPS } from "../theme/shell-classes";

/**
 * A float placed against what holds the page rather than against the window - the selection bar,
 * the Conversation's `Jump to latest`, the shell's status corner, the chord indicator - reads two
 * pairs of edges, each how far in from the window's left edge a band starts and how far in from
 * its right edge the band ends, in pixels:
 *
 * - the column (`--column-start`, `--column-end`): the content box of the column of the page it
 *   acts on - `<main>`, or a drawer that holds its own list - without the column's own scroll bar;
 * - the page's region (`--page-start`, `--page-end`): the band of the window the page owns, its
 *   column widened on each side by the gutter the shell keeps between `<main>`'s content and
 *   whatever stands beside it (`shellMainInset`; a rail's inset is the rail and that gutter), and
 *   never past a panel over a side of the window (`useColumnSide`). Where nothing stands beside
 *   the page its edges are the window's, so a float kept a set distance from them stands where it
 *   would stand against the window, and moves only where something stands there.
 *
 * A fixed element is placed against the window whatever holds it, so a float knows nothing of
 * what stands beside the page: the shell's Navigation column, the margin column, the rails each
 * collapses to, which the shell keeps clear only with `<main>`'s own padding. Its classes read
 * these properties, each with a fallback for a float no column places.
 *
 * The edges change at each frame of a drag of a column's handle, so they are written on each
 * float's own element (`useFloatEdges`), never on an element the page inherits from: a custom
 * property inherits, and one on the document element restyles every element of the page at each
 * change, where one on a float restyles that float alone.
 */
interface Edges {
  readonly columnStart: number;
  readonly columnEnd: number;
  readonly pageStart: number;
  readonly pageEnd: number;
}

/** Where a column publishes its edges and where its floats read them: the edges as last measured,
 *  or none before the first measure, and the floats to tell of each change. */
export interface ColumnEdges {
  edges: Edges | null;
  readonly readers: Set<(edges: Edges | null) => void>;
}

function columnEdges(): ColumnEdges {
  return { edges: null, readers: new Set() };
}

/** The page's column, `<main>`, which the shell measures (`app.tsx`). */
const pageColumn = columnEdges();

/** The column a float reads its edges from: the page's, unless a column that holds its own floats
 *  - the Inbox drawer - provides its own (`useOwnColumnEdges`). */
export const ColumnEdgesContext = createContext<ColumnEdges>(pageColumn);

/** A column of its own for a box that holds floats of its own, to measure with `useColumnEdges`
 *  and to provide to them through `ColumnEdgesContext`. */
export function useOwnColumnEdges(): ColumnEdges {
  const [own] = useState(columnEdges);
  return own;
}

/** Tells each float of `column` its edges, where they changed. */
function publishEdges(column: ColumnEdges, edges: Edges | null): void {
  const held = column.edges;
  if (
    held !== null &&
    edges !== null &&
    held.columnStart === edges.columnStart &&
    held.columnEnd === edges.columnEnd &&
    held.pageStart === edges.pageStart &&
    held.pageEnd === edges.pageEnd
  ) {
    return;
  }
  column.edges = edges;
  for (const read of column.readers) read(edges);
}

/** The panels that stand over a side of the window while they show (`useColumnSide`). */
const sides = new Set<HTMLElement>();

/** The measure of the page's column, which a side panel's coming, going or resizing runs again. */
const pageMeasures = new Set<() => void>();

/**
 * While `active`, makes `ref`'s element a panel over a side of the window: a box fixed against the
 * window's left or right edge. The page's region then ends that side at the panel's inner edge.
 * Where the page makes no room for the panel - the new issue page's Details, open beside the page
 * - and the panel stands over the page's content box, the page's column ends there too, less the
 * gutter the shell keeps between `<main>`'s content and a column beside it (`shellMainInset`), so
 * the floats placed against it cover none of the panel. A panel the page pads for - the issue
 * page's icon rail - leaves the column as the padding put it. A panel that spans the window, as
 * Details does on a phone, is a dialog over the page and takes no side away.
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
 * While `active`, measures the edges of `ref`'s content box, without its own scroll bar, and
 * publishes them to `column`'s floats (`useFloatEdges`): the page's column, `<main>`, with the
 * page's region beside it and the side panels it ends at, or a column of its own
 * (`useOwnColumnEdges`), whose region is its column. They are measured again whenever the box or
 * the window changes size: a column beside it that opens, closes, collapses or is resized changes
 * its width, and so does a change of its own padding, which is how the shell keeps it clear of a
 * rail. Each measure runs before the frame paints, so a float moves in the frame its column does.
 */
export function useColumnEdges(
  ref: RefObject<HTMLElement | null>,
  active: boolean,
  column: ColumnEdges = pageColumn
): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!active || element === null) return;
    const page = column === pageColumn;
    const measure = () => {
      const box = element.getBoundingClientRect();
      const style = getComputedStyle(element);
      // A fixed element's `right` is read from the right edge of the window less its scroll bar.
      const width = document.documentElement.clientWidth;
      // The padding box less any scroll bar of the box's own: `clientLeft` and `clientWidth`.
      const padding = box.left + element.clientLeft;
      let left = padding + parseFloat(style.paddingLeft);
      let right = padding + element.clientWidth - parseFloat(style.paddingRight);
      let pageLeft = left;
      let pageRight = right;
      if (page) {
        // The gutter in pixels: Tailwind's spacing step is a quarter of the root's font size.
        const gutter =
          (SHELL_MAIN_INSET_STEPS *
            parseFloat(getComputedStyle(document.documentElement).fontSize)) /
          4;
        pageLeft = Math.max(box.left, left - gutter);
        pageRight = Math.min(box.right, right + gutter);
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
      }
      publishEdges(column, {
        columnEnd: width - right,
        columnStart: left,
        pageEnd: width - pageRight,
        pageStart: pageLeft,
      });
    };
    const sizes = new ResizeObserver(measure);
    sizes.observe(element);
    window.addEventListener("resize", measure);
    if (page) pageMeasures.add(measure);
    measure();
    return () => {
      sizes.disconnect();
      window.removeEventListener("resize", measure);
      pageMeasures.delete(measure);
      publishEdges(column, null);
    };
  }, [active, column, ref]);
}

/** The custom property of each edge, as a float's classes read it. */
const PROPERTIES: Readonly<Record<keyof Edges, string>> = {
  columnEnd: "--column-end",
  columnStart: "--column-start",
  pageEnd: "--page-end",
  pageStart: "--page-start",
};

/**
 * While `active`, writes the edges of the column `ref`'s float acts on (`ColumnEdgesContext`) as
 * custom properties on the float's own inline style, at once and at each change, so only the float
 * and what it holds restyle. Each property is written only where its value changed, and none is
 * written while the column has no edges, so the float's classes read their fallbacks.
 */
export function useFloatEdges(ref: RefObject<HTMLElement | null>, active = true): void {
  const column = useContext(ColumnEdgesContext);
  useLayoutEffect(() => {
    const element = ref.current;
    if (!active || element === null) return;
    const write = (edges: Edges | null) => {
      for (const [key, property] of Object.entries(PROPERTIES) as [keyof Edges, string][]) {
        const value = edges === null ? "" : `${edges[key]}px`;
        if (element.style.getPropertyValue(property) !== value) {
          if (value === "") element.style.removeProperty(property);
          else element.style.setProperty(property, value);
        }
      }
    };
    column.readers.add(write);
    write(column.edges);
    return () => {
      column.readers.delete(write);
      write(null);
    };
  }, [active, column, ref]);
}
