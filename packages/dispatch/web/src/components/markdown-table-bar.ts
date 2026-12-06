import { textMutedOnCanvas } from "../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { controlPadding } from "./control-names";
import type { MarkdownTableViewState } from "./markdown-table-state";

/**
 * What the line above a Markdown table shares between the frame at rest (`MarkdownTableFrame.tsx`)
 * and its open row (`markdown-table-model-parts.tsx`), which loads apart from it.
 */

/** **Search and filter** and **Close**: the look of a panel's trigger (`PanelTrigger`), at the
 *  compact size of the line above a table. */
export const BAR_BUTTON = `rounded-lg border text-sm font-semibold whitespace-nowrap outline-none focus-visible:ring-2 ${controlPadding.compact} ${focusVisibleRing} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`;

export const BAR_COUNT = `text-xs whitespace-nowrap ${textMutedOnCanvas}`;

/** `30 rows`, `1 row`. */
export function rowsText(count: number): string {
  return `${count} ${count === 1 ? "row" : "rows"}`;
}

/** A change of the table's view in the store. */
export type ViewUpdate = (change: (view: MarkdownTableViewState) => MarkdownTableViewState) => void;

/** Where the focus goes after the press that took the control holding it away: the search box
 *  once **Search and filter** opened the row, **Search and filter** once **Close** shut it or
 *  the sort chip went. */
export type FocusAfter = "search" | "trigger" | null;
