import { type ReactNode, useId, useLayoutEffect, useRef, useState } from "react";
import { textMutedOnSurface } from "../../../dispatch/web/src/theme/shell-classes";

/** The line above a table that is wider than its box. */
export const scrollLine = (columns: number) =>
  `The table scrolls sideways: it has ${columns} column${columns === 1 ? "" : "s"}.`;

/**
 * A table's number of columns: the columns its first row's cells span. No cell of an earlier row
 * reaches down into the first row, so its spans cover every column.
 */
function columnsOf(table: HTMLTableElement) {
  return [...(table.rows[0]?.cells ?? [])].reduce((sum, cell) => sum + cell.colSpan, 0);
}

/**
 * A table in its own box. When the table is wider than the box, as on a narrow screen, it
 * scrolls sideways inside the box, and a line above the box says so and gives its number of
 * columns; the rest of the page keeps its width. The box is measured after each render and
 * when it or the table changes size, so the line shows only while the table does not fit.
 * While it does not fit, the box is also a region named `label` and described by the line, and
 * the keyboard can reach and scroll it, also in a browser that does not focus a scrolling box by
 * itself. While it fits, the box is a plain box: no region, no name and no tab stop. It is one
 * element in both forms, so its table is never mounted again.
 */
export function TableScroll({
  label,
  className = "",
  children,
}: {
  label: string;
  className?: string;
  children: ReactNode;
}) {
  const box = useRef<HTMLDivElement>(null);
  const lineId = useId();
  // The table's columns while it is wider than its box; null while it fits.
  const [columns, setColumns] = useState<number | null>(null);
  const scrolls = columns !== null;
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
      {scrolls && (
        <p id={lineId} className={`mb-1 text-xs ${textMutedOnSurface}`}>
          {scrollLine(columns)}
        </p>
      )}
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: the box has its name only with its region role, while its table scrolls. */}
      <div
        ref={box}
        className="overflow-x-auto"
        role={scrolls ? "region" : undefined}
        aria-label={scrolls ? label : undefined}
        aria-describedby={scrolls ? lineId : undefined}
        tabIndex={scrolls ? 0 : undefined}
      >
        {children}
      </div>
    </div>
  );
}
