import type { Page } from "@playwright/test";

interface HeldFrames {
  readonly cancel: typeof cancelAnimationFrame;
  readonly frames: Map<number, FrameRequestCallback>;
  readonly request: typeof requestAnimationFrame;
}

type FrameWindow = typeof window & { __heldLandingFrames?: HeldFrames };

/** Holds animation-frame work while network answers and React commits can still arrive. */
export async function holdFrames(page: Page): Promise<void> {
  await page.evaluate(() => {
    const target = window as FrameWindow;
    if (target.__heldLandingFrames !== undefined) throw new Error("frames are already held");
    const frames = new Map<number, FrameRequestCallback>();
    target.__heldLandingFrames = {
      cancel: window.cancelAnimationFrame,
      frames,
      request: window.requestAnimationFrame,
    };
    let next = 0;
    window.requestAnimationFrame = (callback) => {
      next += 1;
      frames.set(next, callback);
      return next;
    };
    window.cancelAnimationFrame = (id) => {
      frames.delete(id);
    };
  });
}

/** The pending callbacks, so a row proves it held the landing it means to test. */
export function heldFrameCount(page: Page): Promise<number> {
  return page.evaluate(() => (window as FrameWindow).__heldLandingFrames?.frames.size ?? 0);
}

/** Restores the browser's frame clock and schedules every callback not cancelled while held. */
export async function releaseFrames(page: Page): Promise<void> {
  await page.evaluate(() => {
    const target = window as FrameWindow;
    const held = target.__heldLandingFrames;
    if (held === undefined) return;
    window.requestAnimationFrame = held.request;
    window.cancelAnimationFrame = held.cancel;
    for (const callback of held.frames.values()) held.request.call(window, callback);
    delete target.__heldLandingFrames;
  });
}
