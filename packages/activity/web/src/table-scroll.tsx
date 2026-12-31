import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { textMutedOnSurface } from "../../../dispatch/web/src/theme/shell-classes";

/** The line above a table that is wider than its box. */
export const scrollLine = (columns: number) =>
  `The table scrolls sideways: it has ${columns} column${columns === 1 ? "" : "s"}.`;

/**
 * A table's number of columns: the columns its first row's cells span. No cell of an earlier row
 * reaches down into the first row, so its spans cover every column.
 */
export function columnsOf(table: HTMLTableElement) {
  return [...(table.rows[0]?.cells ?? [])].reduce((sum, cell) => sum + cell.colSpan, 0);
}

/**
 * A table in its own box. When the table is wider than the box, as on a narrow screen, it
 * scrolls sideways inside the box, and a line above the box says so and gives its number of
 * columns; the rest of the page keeps its width. The box is measured after each render and
 * when it or the table changes size, so the line shows only while the table does not fit.
 */
export function TableScroll({
  className = "",
  children,
}: {
  className?: string;
  children: ReactNode;
}) {
  const box = useRef<HTMLDivElement>(null);
  // The table's columns while it is wider than its box; null while it fits.
  const [columns, setColumns] = useState<number | null>(null);
  useLayoutEffect(() => {
    const element = box.current;
    if (!element) return;
    const measure = () => {
      const table = element.querySelector("table");
      setColumns(table && element.scrollWidth - element.clientWidth > 1 ? columnsOf(table) : null);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    for (const child of element.children) observer.observe(child);
    return () => observer.disconnect();
  });
  return (
    <div className={`min-w-0 ${className}`}>
      {columns !== null && (
        <p className={`mb-1 text-xs ${textMutedOnSurface}`}>{scrollLine(columns)}</p>
      )}
      <div ref={box} className="overflow-x-auto">
        {children}
      </div>
    </div>
  );
}
