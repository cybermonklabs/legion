import { createContext, type RefObject, useContext, useLayoutEffect, useState } from "react";

import { SHELL_MAIN_INSET_STEPS } from "../theme/shell-classes";

interface Edges {
  readonly columnStart: number;
  readonly columnEnd: number;
  readonly pageStart: number;
  readonly pageEnd: number;
}

export interface ColumnEdges {
  edges: Edges | null;
  readonly readers: Set<(edges: Edges | null) => void>;
}

function columnEdges(): ColumnEdges {
  return { edges: null, readers: new Set() };
}

const pageColumn = columnEdges();

export const ColumnEdgesContext = createContext<ColumnEdges>(pageColumn);

export function useOwnColumnEdges(): ColumnEdges {
  const [own] = useState(columnEdges);
  return own;
}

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

const sides = new Set<HTMLElement>();
const pageColumnEnds = new Set<HTMLElement>();

const pageMeasures = new Set<() => void>();

function watchPageEdge(element: HTMLElement, elements: Set<HTMLElement>): () => void {
  const remeasure = () => {
    for (const measure of pageMeasures) measure();
  };
  elements.add(element);
  const sizes = new ResizeObserver(remeasure);
  sizes.observe(element);
  remeasure();
  return () => {
    sizes.disconnect();
    elements.delete(element);
    remeasure();
  };
}

export function useColumnSide(ref: RefObject<HTMLElement | null>, active: boolean): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!active || element === null) return;
    return watchPageEdge(element, sides);
  }, [active, ref]);
}

/** Bounds shell floats to the reading column when another column shares the shell's main box. */
export function usePageColumnEnd(element: HTMLElement | null): void {
  useLayoutEffect(() => {
    if (element === null) return;
    return watchPageEdge(element, pageColumnEnds);
  }, [element]);
}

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
      const width = document.documentElement.clientWidth;
      const padding = box.left + element.clientLeft;
      let left = padding + parseFloat(style.paddingLeft);
      let right = padding + element.clientWidth - parseFloat(style.paddingRight);
      let pageLeft = left;
      let pageRight = right;
      if (page) {
        const gutter =
          (SHELL_MAIN_INSET_STEPS *
            parseFloat(getComputedStyle(document.documentElement).fontSize)) /
          4;
        pageLeft = Math.max(box.left, left - gutter);
        pageRight = Math.min(box.right, right + gutter);
        for (const body of pageColumnEnds) {
          const content = body.getBoundingClientRect();
          if (content.width === 0) continue;
          pageRight = Math.min(pageRight, content.right);
          if (content.right < right) right = content.right - gutter;
        }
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

const PROPERTIES: Readonly<Record<keyof Edges, string>> = {
  columnEnd: "--column-end",
  columnStart: "--column-start",
  pageEnd: "--page-end",
  pageStart: "--page-start",
};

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
