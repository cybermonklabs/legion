import type { HTMLAttributes, ReactNode } from "react";

import { tableResizeActive, tableResizeHover } from "../theme/classes";

export type TableResizeEdgeProps = Pick<
  HTMLAttributes<HTMLSpanElement>,
  | "onDoubleClick"
  | "onMouseDown"
  | "onPointerCancel"
  | "onPointerDown"
  | "onPointerMove"
  | "onPointerUp"
  | "onTouchStart"
> & {
  readonly resizing: boolean;
};

/**
 * Shared column-resize drag edge placed at the right edge of a table header cell. Takes the
 * handlers its table drags with: mouse and touch (`DataTable`, through TanStack) or pointer
 * (Markdown tables, for mouse, pen and touch drags). It is pointer-only and hidden from assistive
 * technology: keyboard resizing lives in `ColumnsMenu`.
 */
export function TableResizeEdge({ resizing, ...handlers }: TableResizeEdgeProps): ReactNode {
  return (
    <span
      aria-hidden
      className={`absolute top-0 right-0 h-full w-1.5 cursor-col-resize touch-none select-none ${resizing ? tableResizeActive : tableResizeHover}`}
      {...handlers}
    />
  );
}
