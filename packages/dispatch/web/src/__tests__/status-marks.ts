/** A status mark a reference draws that shows (`StatusGlyph`). A mark kept for a shape its issue's
 *  status no longer takes stays on the page hidden, and holds no `data-status-glyph` while hidden
 *  (`components/kept.tsx`), so this finds the shown marks alone. */
export const SHOWN_STATUS_MARK = "svg[data-status-glyph]";
