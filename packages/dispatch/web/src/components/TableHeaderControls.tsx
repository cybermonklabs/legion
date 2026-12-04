import type {
  DragEventHandler,
  MouseEventHandler,
  PointerEventHandler,
  ReactNode,
  TouchEventHandler,
} from "react";

import {
  surfaceMutedHoverBg,
  tableResizeActive,
  tableResizeHover,
  textMutedOnCanvas,
} from "../theme/classes";
import {
  focusVisibleRing,
  textMutedHoverToSecondary,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import type { ControlSize } from "./control-names";
import { TruncatedText } from "./TruncatedText";

export interface TableSortButtonProps {
  /** Accessible name for the button, required in `iconOnly` mode where no header text sits inside
   *  the button. `aria-sort` stays on the enclosing `<th>`, never on this button. */
  readonly ariaLabel?: string;
  readonly children?: ReactNode;
  readonly className?: string;
  /** Current sort direction of this column (`"asc"`, `"desc"`, or `false` when unsorted). */
  readonly direction: "asc" | "desc" | false;
  readonly draggable?: boolean;
  /** Draws a compact icon-only sort button (`▲`, `▼`, or neutral `↕`) beside editable header text
   *  in Markdown tables. When false or omitted, draws the full `DataTable` header button. */
  readonly iconOnly?: boolean;
  /** Right-aligned numeric header in `DataTable` mode: places the sort glyph before the label. */
  readonly numeric?: boolean;
  readonly onClick?: MouseEventHandler<HTMLButtonElement>;
  readonly onDragEnd?: DragEventHandler<HTMLButtonElement>;
  readonly onDragStart?: DragEventHandler<HTMLButtonElement>;
  readonly size?: ControlSize;
  readonly title?: string;
  /** Allows multi-line header text in `DataTable` mode; defaults to `numeric`. */
  readonly wrap?: boolean;
}

/**
 * Shared sort trigger for a table header cell, driven by plain values rather than a TanStack
 * `Header` or `Column`. `DataTable` draws it around the header label; Markdown tables draw it in
 * `iconOnly` mode beside editable header text.
 */
export function TableSortButton({
  ariaLabel,
  children,
  className,
  direction,
  draggable,
  iconOnly = false,
  numeric = false,
  onClick,
  onDragEnd,
  onDragStart,
  size,
  title,
  wrap = numeric,
}: TableSortButtonProps): ReactNode {
  if (iconOnly) {
    const iconSize = size === "comfortable" ? "min-h-8 min-w-8" : "min-h-6 min-w-6";
    const iconTone = direction === false ? textMutedHoverToSecondary : textSecondaryOnSurface;
    const baseClass = `inline-flex shrink-0 items-center justify-center rounded px-1 text-xs leading-none outline-none focus-visible:ring-2 ${iconSize} ${focusVisibleRing} ${surfaceMutedHoverBg} ${iconTone}`;
    return (
      <button
        aria-label={ariaLabel}
        className={className === undefined ? baseClass : `${baseClass} ${className}`}
        data-markdown-table-sort=""
        draggable={draggable}
        onClick={onClick}
        onDragEnd={onDragEnd}
        onDragStart={onDragStart}
        title={title}
        type="button"
      >
        <span aria-hidden="true">
          {direction === "asc" ? "▲" : direction === "desc" ? "▼" : "↕"}
        </span>
      </button>
    );
  }

  const mark =
    wrap && direction === false ? null : (
      <span className={`shrink-0 ${textMutedOnCanvas}`}>
        {direction === "asc" ? "▲" : direction === "desc" ? "▼" : ""}
      </span>
    );
  const baseClass = `flex min-w-0 items-center gap-1 ${numeric ? "text-right" : wrap ? "text-left" : "whitespace-nowrap"}`;
  return (
    <button
      aria-label={ariaLabel}
      className={className === undefined ? baseClass : `${baseClass} ${className}`}
      draggable={draggable}
      onClick={onClick}
      onDragEnd={onDragEnd}
      onDragStart={onDragStart}
      title={title}
      type="button"
    >
      {numeric ? mark : null}
      {numeric || wrap ? children : <TruncatedText className="min-w-0">{children}</TruncatedText>}
      {numeric ? null : mark}
    </button>
  );
}

export interface TableResizeEdgeProps {
  /** Defaults to `true`: the resize edge is pointer-only, while keyboard resizing lives in
   *  `ColumnsMenu`. */
  readonly ariaHidden?: boolean;
  readonly className?: string;
  /** Optional `data-resize` attribute (`true` writes `""`, a string writes that value). */
  readonly dataResize?: boolean | string;
  readonly onDoubleClick?: MouseEventHandler<HTMLSpanElement>;
  readonly onMouseDown?: MouseEventHandler<HTMLSpanElement>;
  readonly onPointerCancel?: PointerEventHandler<HTMLSpanElement>;
  readonly onPointerDown?: PointerEventHandler<HTMLSpanElement>;
  readonly onPointerMove?: PointerEventHandler<HTMLSpanElement>;
  readonly onPointerUp?: PointerEventHandler<HTMLSpanElement>;
  readonly onTouchStart?: TouchEventHandler<HTMLSpanElement>;
  readonly resizing: boolean;
}

/**
 * Shared column-resize drag edge placed at the right edge of a table header cell. Accepts
 * mouse/touch handlers (`DataTable` via TanStack) and pointer handlers (Markdown tables for mouse,
 * pen, and touch drags).
 */
export function TableResizeEdge({
  ariaHidden = true,
  className,
  dataResize,
  onDoubleClick,
  onMouseDown,
  onPointerCancel,
  onPointerDown,
  onPointerMove,
  onPointerUp,
  onTouchStart,
  resizing,
}: TableResizeEdgeProps): ReactNode {
  const baseClass = `absolute top-0 right-0 h-full w-1.5 cursor-col-resize touch-none select-none ${resizing ? tableResizeActive : tableResizeHover}`;
  const resizeAttr =
    dataResize === true ? "" : typeof dataResize === "string" ? dataResize : undefined;
  return (
    <span
      aria-hidden={ariaHidden || undefined}
      className={className === undefined ? baseClass : `${baseClass} ${className}`}
      data-resize={resizeAttr}
      onDoubleClick={onDoubleClick}
      onMouseDown={onMouseDown}
      onPointerCancel={onPointerCancel}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={onPointerUp}
      onTouchStart={onTouchStart}
    />
  );
}
