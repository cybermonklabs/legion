/** A top and a bottom, in the window. */
export interface Span {
  readonly bottom: number;
  readonly top: number;
}

/** The top and bottom, in the window, of what `box` shows of what it holds: inside its border
 *  and above a horizontal scrollbar. */
export function shownSpan(box: Element): Span {
  const top = box.getBoundingClientRect().top + box.clientTop;
  return { bottom: top + box.clientHeight, top };
}

/** Scrolls `box` the least that shows `span` whole in `shown`, the part of the window the box
 *  shows what it holds in: up to `span`'s top where it starts above `shown`, down to its bottom
 *  where it ends below, and not at all where it stands whole. */
export function scrollToShow(box: Element, span: Span, shown: Span): void {
  let by = 0;
  if (span.top < shown.top) by = span.top - shown.top;
  else if (span.bottom > shown.bottom) by = span.bottom - shown.bottom;
  if (by !== 0) box.scrollTop += by;
}

/** How a shared panel closed: by Escape, Tab out, pointer press outside, a dialog opening, or
 *  its anchor leaving the page. */
export type PanelDismissal = "dialog" | "escape" | "gone" | "press" | "tab";
