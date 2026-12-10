/** A status mark a reference draws that shows (`StatusGlyph`). A mark kept for a shape its issue's
 *  status no longer takes stays on the page hidden by its own inline `display: none`, since an svg
 *  takes no `hidden` (`components/kept.tsx`), so a count of every mark counts it. */
export const SHOWN_STATUS_MARK = 'svg[data-status-glyph]:not([style*="display: none"])';
