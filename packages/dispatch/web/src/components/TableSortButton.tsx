import type { MouseEventHandler, ReactNode } from "react";

import { surfaceMutedHoverBg } from "../theme/classes";
import {
  focusVisibleRing,
  textMutedHoverToSecondary,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import type { ControlSize } from "./control-names";

export interface TableSortButtonProps {
  /** Accessible name for the button, where no header text sits inside it. `aria-sort` stays on
   *  the enclosing `<th>`, never on this button. */
  readonly ariaLabel: string;
  /** Current sort direction of this column (`"asc"`, `"desc"`, or `false` when unsorted). */
  readonly direction: "asc" | "desc" | false;
  readonly onClick?: MouseEventHandler<HTMLButtonElement>;
  readonly size?: ControlSize;
}

/**
 * The compact icon-only sort control (`▲`, `▼`, or neutral `↕`) a Markdown table's frame draws
 * beside the editable header text (`MarkdownTableFrame.tsx`), driven by plain values rather than
 * a TanStack `Header` or `Column`. It loads with the frame, apart from the page's first load.
 */
export function TableSortButton({
  ariaLabel,
  direction,
  onClick,
  size,
}: TableSortButtonProps): ReactNode {
  const iconSize = size === "comfortable" ? "min-h-8 min-w-8" : "min-h-6 min-w-6";
  const iconTone = direction === false ? textMutedHoverToSecondary : textSecondaryOnSurface;
  // The glyph is not part of the header's words: a DOM reader of the cells must still read
  // their content without the sort controls.
  const icon =
    direction === "asc"
      ? "before:content-['▲']"
      : direction === "desc"
        ? "before:content-['▼']"
        : "before:content-['↕']";
  return (
    <button
      aria-label={ariaLabel}
      className={`inline-flex shrink-0 items-center justify-center rounded px-1 text-xs leading-none outline-none focus-visible:ring-2 ${iconSize} ${focusVisibleRing} ${surfaceMutedHoverBg} ${iconTone}`}
      onClick={onClick}
      type="button"
    >
      <span aria-hidden="true" className={icon} />
    </button>
  );
}
