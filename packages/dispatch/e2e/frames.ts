import { expect, type JSHandle, type Locator, type Page } from "@playwright/test";

import { onBody } from "./keyboard-issue";

/** Waits two callbacks queued through `page`'s global `requestAnimationFrame`.
 *  Without `page.clock`, those callbacks run on browser rendering frames.
 *  With `page.clock`, they follow callbacks queued on that clock, not necessarily browser rendering.
 *  `readHeader` (`ask-header-reader.ts`) needs native frames to wait for `ResizeObserver` layout,
 *  so it cannot use this helper. */
export function nextFrames(page: Page): Promise<void> {
  return page.evaluate(() => {
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    return frames.promise;
  });
}

interface HeldAnimationFrames {
  cancelAnimationFrame: typeof cancelAnimationFrame;
  frames: Map<number, FrameRequestCallback>;
  requestAnimationFrame: typeof requestAnimationFrame;
}

const heldAnimationFramesKey = "__dispatchHeldAnimationFrames";

/** Runs `during` with the page's animation frames held, then runs every frame it requested, however
 *  `during` ends: a frame-scheduled step, such as the editor's layout report or a dialog's move of
 *  the focus to its field, waits until it is over. `during` is handed a read of how many frames the
 *  hold holds at that moment. Each held frame goes back to the page's own `requestAnimationFrame`,
 *  so it runs in the page's next frame, before a frame asked for after this returns
 *  (`nextFrames`). */
export async function withAnimationFramesHeld(
  page: Page,
  during: (framesHeld: () => Promise<number>) => Promise<void>
): Promise<void> {
  await page.evaluate((key) => {
    const target = window as typeof window & { [key: string]: HeldAnimationFrames | undefined };
    const frames = new Map<number, FrameRequestCallback>();
    let nextID = 0;
    target[key] = {
      cancelAnimationFrame: window.cancelAnimationFrame,
      frames,
      requestAnimationFrame: window.requestAnimationFrame,
    };
    window.requestAnimationFrame = ((callback: FrameRequestCallback) => {
      nextID += 1;
      frames.set(nextID, callback);
      return nextID;
    }) as typeof requestAnimationFrame;
    window.cancelAnimationFrame = ((frame: number) => {
      frames.delete(frame);
    }) as typeof cancelAnimationFrame;
  }, heldAnimationFramesKey);
  try {
    await during(() =>
      page.evaluate((key) => {
        const target = window as typeof window & { [key: string]: HeldAnimationFrames | undefined };
        return target[key]?.frames.size ?? 0;
      }, heldAnimationFramesKey)
    );
  } finally {
    await page.evaluate((key) => {
      const target = window as typeof window & { [key: string]: HeldAnimationFrames | undefined };
      const held = target[key];
      if (held === undefined) {
        return;
      }
      window.requestAnimationFrame = held.requestAnimationFrame;
      window.cancelAnimationFrame = held.cancelAnimationFrame;
      for (const callback of held.frames.values()) {
        held.requestAnimationFrame.call(window, callback);
      }
      delete target[key];
    }, heldAnimationFramesKey);
  }
}

/** The `scrollTop` a scroll box settles at: `target`'s own when it is a locator, the document's
 *  when it is a page. It is read in the page once it has held still for `stillFrames` frames
 *  running. The wait is frames rather than time, since a wheel step's scroll and a smooth scroll
 *  a link started both land over frames, and so does a box the page pulls back. Ten frames is
 *  long enough for a smooth scroll to have ended; a caller whose scroll lands sooner passes fewer.
 *  A frame WebKit holds back is given up on after 100 ms, as an armed press gives it up
 *  (`FRAME_WAIT_MS`, `@legion/design/components/after-components`), and a box still moving after twenty times
 *  `stillFrames` frames is read where it stands. */
export function settledScrollTop(target: Locator | Page, stillFrames = 10): Promise<number> {
  return settledScrollProperty(target, "scrollTop", stillFrames);
}

/** Reads the document's scroll height after ten unchanged frames or at the 200-frame bound. */
export function settledPageHeight(page: Page): Promise<number> {
  return settledScrollProperty(page, "scrollHeight", 10);
}

function settledScrollProperty(
  target: Locator | Page,
  property: "scrollTop" | "scrollHeight",
  stillFrames: number
): Promise<number> {
  // In standards mode the root element holds the document's scroll metrics
  // (`web/index.html` opens with its doctype).
  const box = "mainFrame" in target ? target.locator(":root") : target;
  return box.evaluate(
    async (node, { property, stillFrames }) => {
      let last = node[property];
      for (let still = 0, frames = 0; still < stillFrames && frames < stillFrames * 20; frames++) {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => drawn.resolve());
        setTimeout(drawn.resolve, 100);
        await drawn.promise;
        const current = node[property];
        still = current === last ? still + 1 : 0;
        last = current;
      }
      return last;
    },
    { property, stillFrames }
  );
}

/** Where the window and each scroll box `scrollOffsets` holds stand: each box's `scrollTop` and
 *  `scrollLeft`, and the window's `scrollX` and `scrollY`. */
interface ScrollOffsets {
  boxes: number[][];
  window: number[];
}

/** Every element of `page` that scrolls as this is called - a scroll size past the client size on
 *  an axis whose overflow is not visible - held, so a later read reads the same elements. */
function scrollingBoxes(page: Page): Promise<JSHandle<Element[]>> {
  return page.evaluateHandle(() =>
    Array.from(document.querySelectorAll("*")).filter((element) => {
      const tall = element.scrollHeight > element.clientHeight;
      const wide = element.scrollWidth > element.clientWidth;
      // Most elements of a page fit their box, so the style is read only for one that does not.
      if (!tall && !wide) return false;
      const style = getComputedStyle(element);
      return (tall && style.overflowY !== "visible") || (wide && style.overflowX !== "visible");
    })
  );
}

/**
 * Reads where the window and every box of the page that scrolls stand, each time the function
 * this answers is called. The boxes are those that scroll as this is called (`scrollingBoxes`),
 * so each later call reads its offsets again from the same element. A row reads it before a
 * change and after it, to see that nothing scrolled.
 */
export async function scrollOffsets(page: Page): Promise<() => Promise<ScrollOffsets>> {
  const boxes = await scrollingBoxes(page);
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
 *  still there two frames later, so a late move fails too. `landed` names the change in each
 *  failure's message. */
async function expectFocusStaysOnBody(page: Page, landed: string): Promise<void> {
  await expect
    .poll(() => onBody(page), `the focus did not stay on the page's body as ${landed}`)
    .toBe(true);
  await nextFrames(page);
  expect(await onBody(page), `the focus left the page's body a frame after ${landed}`).toBe(true);
}

/** Reads, once the change a row waits for has landed, that the focus is on the page's body and
 *  still there two frames later (`expectFocusStaysOnBody`), and that nothing scrolled since
 *  `before` was read through `offsets` (`scrollOffsets`). `landed` names the change in each
 *  failure's message. */
export async function expectStillOnBody(
  page: Page,
  offsets: () => Promise<ScrollOffsets>,
  before: ScrollOffsets,
  landed: string
): Promise<void> {
  await expectFocusStaysOnBody(page, landed);
  expect(await offsets(), `the page or a box in it scrolled as ${landed}`).toEqual(before);
}

/** Where the window and every scroll box but one stand, how far across that one box stands, and
 *  where each named element in its view stands in it: `[name, distance of its top from the box's
 *  top edge]`. */
interface ViewPlaces {
  across: number;
  boxes: number[][];
  inView: [string, number][];
  window: number[];
}

/**
 * Reads, each time the function this answers is called, where the window and every box of the
 * page that scrolls stand, as `scrollOffsets` does, but for the box that holds the elements
 * `items` selects: for that box it reads how far across it stands, and where each of those
 * elements in its view stands, its top's distance from the box's top edge, named by its `name`
 * attribute, which names each such element once. The box is the nearest box that scrolls
 * (`scrollingBoxes`) above the first element `items` selects, held with the others as this is
 * called. It throws where no box that scrolls holds that element. A box can keep the reader's
 * view still by scrolling, as the page's anchor and the browser's own scroll anchoring do when
 * something is drawn above the view: its own offset down then moves by what was drawn, and what
 * the reader sees in it does not.
 */
export async function viewPlaces(
  page: Page,
  items: string,
  name: string
): Promise<() => Promise<ViewPlaces>> {
  const held = await page.evaluateHandle(
    ({ scrolling, selector }) => {
      let box = document.querySelector(selector)?.parentElement ?? null;
      while (box !== null && !scrolling.includes(box)) box = box.parentElement;
      if (box === null) throw new Error(`no box that scrolls holds ${selector}`);
      return { box, others: scrolling.filter((element) => element !== box) };
    },
    { scrolling: await scrollingBoxes(page), selector: items }
  );
  return () =>
    page.evaluate(
      ({ scrolling, selector, attribute }) => {
        const inView: [string, number][] = [];
        const edges = scrolling.box.getBoundingClientRect();
        for (const item of scrolling.box.querySelectorAll(selector)) {
          const at = item.getBoundingClientRect();
          if (at.bottom > edges.top && at.top < edges.bottom) {
            inView.push([item.getAttribute(attribute) ?? "", Math.round(at.top - edges.top)]);
          }
        }
        return {
          across: scrolling.box.scrollLeft,
          boxes: scrolling.others.map((other) => [other.scrollTop, other.scrollLeft]),
          inView,
          window: [window.scrollX, window.scrollY],
        };
      },
      { attribute: name, scrolling: held, selector: items }
    );
}

/** Reads, once the change a row waits for has landed, that the focus is on the page's body and
 *  still there two frames later (`expectFocusStaysOnBody`), that the window and every box but the
 *  one `places` reads the view of stand where they stood, that box across included, and that each
 *  element that stood in that box's view as `before` was read stands at the same line of it
 *  (`viewPlaces`). It refuses a `before` with no element in that view, before it reads anything,
 *  since the row would then compare nothing. The box's own offset down is not compared: an
 *  element drawn above its view moves it by that element's height, and what the reader sees
 *  stands still. `landed` names the change in each failure's message. */
export async function expectViewStillOnBody(
  page: Page,
  places: () => Promise<ViewPlaces>,
  before: ViewPlaces,
  landed: string
): Promise<void> {
  expect(
    before.inView.length,
    `the row compares nothing: no element stood in the box's view as \`before\` was read, so none can be seen to move as ${landed}`
  ).toBeGreaterThan(0);
  await expectFocusStaysOnBody(page, landed);
  const after = await places();
  expect(
    { across: after.across, boxes: after.boxes, window: after.window },
    `the page or a box in it scrolled as ${landed}`
  ).toEqual({ across: before.across, boxes: before.boxes, window: before.window });
  const now = new Map(after.inView);
  expect(
    before.inView.map(([item]) => [item, now.get(item)]),
    `what the reader saw in the box moved as ${landed}`
  ).toEqual(before.inView);
}
