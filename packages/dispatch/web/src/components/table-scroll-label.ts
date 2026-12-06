/** Accessible name for a horizontally scrolling table container, shared between
 *  `MarkdownTableFrame` and `features/issue-page/RowText.tsx` (`scrollerName`). */
export const TABLE_SCROLL_LABEL = "Table, scrolls sideways";

/** A row of the new issue page's outline, whose `RowText` owns the tab stop of each box in its
 *  words that scrolls, a table frame's among them (`useOutOfTabOrder`'s `keepScrollers`). Words
 *  the page draws outside a row - a handoff in the History - leave the stop to the frame. */
export const OUTLINE_ROW = "[data-node-row]";
