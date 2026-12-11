import type { Locator, Page } from "@playwright/test";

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
 *  (`FRAME_WAIT_MS`, `@legion/design/components/focus-place`), and a box still moving after twenty times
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
