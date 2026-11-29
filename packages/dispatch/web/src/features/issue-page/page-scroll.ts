/**
 * The page's own scrolls of the window, told apart from every other: a script's, find in page's,
 * an assistive tool's. The outline's hold on a row (`IssueTree.tsx`'s `holdOnScreen`) ends at the
 * first scroll the page did not make, as it ends at a reader's act, and holds on through the
 * page's own, so a landing still holds while the outline arrives.
 *
 * A `scroll` event says only that the window moved, in a frame after it did. So the page makes
 * each of its own scrolls through `scrollPageBy` - the landing's, its guard's and the hold's
 * (`identity-block.ts`'s `bringOnScreen`), the slices' anchoring (`drawn-in-slices.ts`), the
 * clamps' (`clamp-measurer.ts`) - and each notes where it left the window; a `scroll` event that
 * finds the window anywhere else was made by something else. Where the page's own anchoring found
 * the window already where it holds it, the browser's anchoring for the same rows having moved it
 * there, that place is noted as the page's too (`notePageScroll`).
 */

/** Where the page's own last scroll left the window, as `window.scrollY` read it. */
let placed: number | undefined;

/** Scrolls the window by `options`, as `window.scrollBy` does, as the page's own scroll. */
export function scrollPageBy(options: ScrollToOptions): void {
  window.scrollBy(options);
  notePageScroll();
}

/** Notes where the window stands now as where the page's own scroll left it. */
export function notePageScroll(): void {
  placed = window.scrollY;
}

/**
 * Aborts `controller` at the first `scroll` event that finds the window anywhere but where the
 * page's own last scroll left it: a scroll the page did not make. Where the window stands as this
 * is called is taken as the page's own, since the caller holds from there.
 */
export function abortOnForeignScroll(controller: AbortController): void {
  notePageScroll();
  window.addEventListener(
    "scroll",
    () => {
      if (window.scrollY !== placed) controller.abort();
    },
    { passive: true, signal: controller.signal }
  );
}
