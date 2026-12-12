/** Below Tailwind's `xl`: the margin is a sheet and the sidebar a drawer. The exact inverse of the
 *  `xl:` classes, which is how Tailwind writes `max-xl:`, and in `rem` for `MD_VIEWPORT_QUERY`'s
 *  reason: this query chooses whether the shell renders the compact bar with its Menu or the
 *  sidebar, and the `xl:` classes whether either is shown, so a pixel query here would leave a
 *  reader whose default font is not 16 px a band of widths in which neither is drawn - from
 *  1280 px to 1599 px at a 20 px default, and from 960 px to 1279 px at a 12 px one. */
export const COMPACT_VIEWPORT_QUERY = "(width < 80rem)";
/** Below Tailwind's `md`: a phone, where a margin thread opens full-screen. */
export const PHONE_VIEWPORT_QUERY = "(max-width: 767px)";
/** `packages/design/css/variants.css`'s `narrow-or-short` variant, as a query: a phone, or any
 *  screen shorter than 500 px (a phone in landscape). The two must keep saying the same pixels. */
export const NARROW_OR_SHORT_VIEWPORT_QUERY = `${PHONE_VIEWPORT_QUERY}, (max-height: 500px)`;
/** Tailwind's `md` itself: true exactly when the `md:` classes apply. A caller that pairs this
 *  query with `md:` classes on the same element must keep the two in step, since a predicate a
 *  pixel out leaves a fractional viewport width - zoom, a fractional device-pixel ratio - with
 *  one answer from the query and the other from the classes. The unit matters as much as the
 *  number: Tailwind declares `md` as `48rem` (`--breakpoint-md` in its `theme.css`), and a media
 *  query's `rem` is the browser's default font size, so `768px` agrees with it only at a 16 px
 *  default; at a 20 px one the `md:` classes switch at 960 px while a pixel query still would at
 *  768. */
export const MD_VIEWPORT_QUERY = "(min-width: 48rem)";
/** Tailwind's `xl`: from 1280 px the Inbox shows its reading pane beside the list. In `rem`, and
 *  for `MD_VIEWPORT_QUERY`'s reason: it is paired with `xl:` classes, which Tailwind declares at
 *  `80rem`, so only a `rem` query switches with them at any default font size. */
export const READING_PANE_QUERY = "(min-width: 80rem)";
