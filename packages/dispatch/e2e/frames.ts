import { expect, type Locator, type Page } from "@playwright/test";

import { onBody } from "./keyboard-issue";

/** Waits two rendering frames in `page`. Whatever the browser has just been given - a key press,
 *  a click, a viewport change - its own handler and the render React queued for it are both done
 *  within them, so a row that reads the page after this reads what that event produced rather
 *  than what was on screen before it. */
export function nextFrames(page: Page): Promise<void> {
  return page.evaluate(() => {
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    return frames.promise;
  });
}

/** The `scrollTop` a scroll box settles at: `target`'s own when it is a locator, the document's
 *  when it is a page. It is read in the page once it has held still for `stillFrames` frames
 *  running. The wait is frames rather than time, since a wheel step's scroll and a smooth scroll
 *  a link started both land over frames, and so does a box the page pulls back. Ten frames is
 *  long enough for a smooth scroll to have ended; a caller whose scroll lands sooner passes fewer.
 *  A frame WebKit holds back is given up on after 100 ms, as an armed press gives it up
 *  (`FRAME_WAIT_MS`, components/focus-place.ts), and a box still moving after twenty times
 *  `stillFrames` frames is read where it stands. */
export function settledScrollTop(target: Locator | Page, stillFrames = 10): Promise<number> {
  // A page scrolls its document, whose offset its root element holds: every page of the app is
  // drawn in standards mode (`web/index.html` opens with its doctype).
  const box = "mainFrame" in target ? target.locator(":root") : target;
  return box.evaluate(async (node, needed) => {
    let last = node.scrollTop;
    for (let still = 0, frames = 0; still < needed && frames < needed * 20; frames++) {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      setTimeout(drawn.resolve, 100);
      await drawn.promise;
      still = node.scrollTop === last ? still + 1 : 0;
      last = node.scrollTop;
    }
    return last;
  }, stillFrames);
}

/** Where the window and each scroll box `scrollOffsets` holds stand: each box's `scrollTop` and
 *  `scrollLeft`, and the window's `scrollX` and `scrollY`. */
interface ScrollOffsets {
  boxes: number[][];
  window: number[];
}

/**
 * Reads where the window and every box of the page that scrolls stand, each time the function
 * this answers is called. The boxes are those that scroll as this is called - a scroll size past
 * the client size on an axis whose overflow is not visible - held, so each later call reads its
 * offsets again from the same element. A row reads it before a change and after it, to see that
 * nothing scrolled.
 */
export async function scrollOffsets(page: Page): Promise<() => Promise<ScrollOffsets>> {
  const boxes = await page.evaluateHandle(() =>
    Array.from(document.querySelectorAll("*")).filter((element) => {
      const tall = element.scrollHeight > element.clientHeight;
      const wide = element.scrollWidth > element.clientWidth;
      // Most elements of a page fit their box, so the style is read only for one that does not.
      if (!tall && !wide) return false;
      const style = getComputedStyle(element);
      return (tall && style.overflowY !== "visible") || (wide && style.overflowX !== "visible");
    })
  );
  return () =>
    page.evaluate(
      (scrolling) => ({
        boxes: scrolling.map((box) => [box.scrollTop, box.scrollLeft]),
        window: [window.scrollX, window.scrollY],
      }),
      boxes
    );
}

/** Reads, once the change a row waits for has landed, that the focus is on the page's body, and
 *  still there two frames later, so a late move fails too, and that nothing scrolled since
 *  `before` was read through `offsets` (`scrollOffsets`). `landed` names the change in each
 *  failure's message. */
export async function expectStillOnBody(
  page: Page,
  offsets: () => Promise<ScrollOffsets>,
  before: ScrollOffsets,
  landed: string
): Promise<void> {
  await expect
    .poll(() => onBody(page), `the focus did not stay on the page's body as ${landed}`)
    .toBe(true);
  await nextFrames(page);
  expect(await onBody(page), `the focus left the page's body a frame after ${landed}`).toBe(true);
  expect(await offsets(), `the page or a box in it scrolled as ${landed}`).toEqual(before);
}
