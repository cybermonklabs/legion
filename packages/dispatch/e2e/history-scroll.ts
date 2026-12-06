import type { Page } from "@playwright/test";

/**
 * Where a reader is in the issue's history, and how a test moves them.
 *
 * The history is drawn in Details, which scrolls in a box of its own
 * at every width (`features/margin/MarginSheet.tsx`'s drawer box, `overflow-y-auto`), and in the
 * page's own column wherever no drawer holds the panel. So where the reader is is that box's
 * scroll, and scrolling the window instead moves the history not at all. The box is the nearest
 * ancestor of the history whose `overflow-y` is `auto` or `scroll` and whose content is taller
 * than it, searched up to the root, or the window where there is none. The page's own search
 * (`scrollingAncestor` in `features/issue-page/scroll-box.ts`, by which the history's
 * `ViewportAnchor` and Details' landing hold find the box they keep a place in) differs: it
 * takes the nearest such box whether or not its content is taller than it, and stops below
 * `body`. The two find the same box where that nearest box below `body` has content to scroll.
 */
const FIND_SCROLLPORT = `(() => {
  const history = document.querySelector('[data-testid="issue-history"]');
  for (let node = history?.parentElement; node != null; node = node.parentElement) {
    const overflow = getComputedStyle(node).overflowY;
    if ((overflow === "auto" || overflow === "scroll") && node.scrollHeight > node.clientHeight) {
      return node;
    }
  }
  return null;
})()`;

/** Where the reader is in the history's box (`top`, its scroll offset), and the furthest that box
 *  can be scrolled (`end`, its content's height less its own). Where no box of its own scrolls
 *  the history - the sidebar holds it in the page's flow (the design's 11.2) - it is the page's
 *  own scroll and the page's own end. */
export function historyScrollRange(page: Page): Promise<{ end: number; top: number }> {
  return page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) {
      const root = document.documentElement;
      return {
        end: Math.max(0, root.scrollHeight - window.innerHeight),
        top: Math.round(window.scrollY),
      };
    }
    return { end: port.scrollHeight - port.clientHeight, top: port.scrollTop };
  })()`) as Promise<{ end: number; top: number }>;
}

/** The history's own scroll offset, which is the window's where the page is that box. */
export function historyScrollTop(page: Page): Promise<number> {
  return page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    return port === null ? window.scrollY : port.scrollTop;
  })()`) as Promise<number>;
}

/** Scrolls the history to `top`, in whichever box it scrolls in. */
export async function scrollHistoryTo(page: Page, top: number): Promise<void> {
  await page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) window.scrollTo(0, ${top});
    else port.scrollTo({ top: ${top} });
  })()`);
}

/** Moves the reader `delta` pixels down the history, in whichever box it scrolls in. */
export async function scrollHistoryBy(page: Page, delta: number): Promise<void> {
  await page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) window.scrollBy(0, ${delta});
    else port.scrollBy({ top: ${delta} });
  })()`);
}

/** The box the history is clipped to: the scrollport's own, or, where the page itself scrolls
 *  it, the band the page places content in - the window less its `scroll-padding`, which keeps
 *  the band that stays at the top of the screen clear of whatever a scroll brings into view
 *  (`styles.css`, `placingPort` in `features/doc/readers-place.ts`). It is what the page
 *  measures the reader's place against (`features/shell/ViewportAnchor.tsx`'s `rowAtCenter`,
 *  Details' own landings), so a test that reads where the reader is reads the same box. */
export function historyViewport(page: Page): Promise<{ bottom: number; top: number }> {
  return page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) {
      const onPage = getComputedStyle(document.documentElement);
      return {
        bottom: window.innerHeight - (Number.parseFloat(onPage.scrollPaddingBottom) || 0),
        top: Number.parseFloat(onPage.scrollPaddingTop) || 0,
      };
    }
    const box = port.getBoundingClientRect();
    return { bottom: box.bottom, top: box.top };
  })()`) as Promise<{ bottom: number; top: number }>;
}

/** The scroll padding the history's own scrollport keeps at its top: what a landing made with
 *  `block: "start"` leaves between the view's box and the element it brings there (the browser's
 *  own rule for `scroll-padding-top`). Where the page itself scrolls the history, that padding
 *  is already inside `historyViewport`'s band, so there is none left over. */
export function historyScrollPadding(page: Page): Promise<number> {
  return page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) return 0;
    return Number.parseFloat(getComputedStyle(port).scrollPaddingTop) || 0;
  })()`) as Promise<number>;
}
