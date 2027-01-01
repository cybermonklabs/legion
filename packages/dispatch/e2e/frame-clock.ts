import type { Page } from "./test";

const FRAME_MS = 1_000 / 60;

declare global {
  interface Window {
    __frameClock?: { now: number; frameMs: number };
  }
}

export function startFrameClock(page: Page): Promise<void> {
  return page.evaluate((step) => {
    if (window.__frameClock !== undefined) return;
    const clock = { now: 0, frameMs: step };
    window.__frameClock = clock;
    const ages = new WeakMap<Animation, number>();
    let last: number | undefined;
    const tick = (t: number) => {
      clock.now += step;
      clock.frameMs = t - (last ?? t - step);
      last = t;
      for (const transition of document.getAnimations()) {
        if (!(transition instanceof CSSTransition)) continue;
        const held = ages.get(transition);
        const age =
          held === undefined ? Math.min(Number(transition.currentTime ?? 0), step) : held + step;
        if (held === undefined) transition.pause();
        ages.set(transition, age);
        if (age >= Number(transition.effect?.getComputedTiming().endTime)) transition.finish();
        else transition.currentTime = age;
      }
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }, FRAME_MS);
}

export async function waitFrames(page: Page, ms: number): Promise<void> {
  const until = await page.evaluate((ms) => (window.__frameClock?.now ?? Number.NaN) + ms, ms);
  await page.waitForFunction((until) => (window.__frameClock?.now ?? 0) >= until, until);
}
