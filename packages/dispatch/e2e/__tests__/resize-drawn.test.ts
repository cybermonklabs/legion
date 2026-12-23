import { afterEach, expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import { resizeDrawn } from "../layout-check";

const globals = globalThis as unknown as {
  document?: { documentElement: object };
  requestAnimationFrame?: (callback: (time: number) => void) => number;
  ResizeObserver?: unknown;
  window?: { innerWidth: number };
};
const saved = {
  document: globals.document,
  requestAnimationFrame: globals.requestAnimationFrame,
  ResizeObserver: globals.ResizeObserver,
  window: globals.window,
};

afterEach(() => {
  globals.document = saved.document;
  globals.requestAnimationFrame = saved.requestAnimationFrame;
  globals.ResizeObserver = saved.ResizeObserver;
  globals.window = saved.window;
});

test("resizeDrawn returns only once the page's size observers have run at the new width and the frame they queued has drawn", async () => {
  const window = { innerWidth: 1280 };
  globals.window = window;
  globals.document = { documentElement: {} };
  let frames: (() => void)[] = [];
  globals.requestAnimationFrame = (callback) => {
    if (frames.length === 0) setTimeout(() => runFrame(), 0);
    frames.push(() => callback(0));
    return frames.length;
  };
  const runFrame = () => {
    const due = frames;
    frames = [];
    for (const callback of due) callback();
  };
  const observers: { callback: () => void; observing: boolean }[] = [];
  globals.ResizeObserver = class {
    readonly entry: { callback: () => void; observing: boolean };
    constructor(callback: () => void) {
      this.entry = { callback, observing: false };
      observers.push(this.entry);
    }
    observe() {
      this.entry.observing = true;
      setTimeout(() => {
        if (this.entry.observing) this.entry.callback();
      }, 0);
    }
    disconnect() {
      this.entry.observing = false;
    }
  };
  let seen = window.innerWidth;
  let redrawnAt: number | undefined;
  new (globals.ResizeObserver as new (callback: () => void) => { observe(): void })(() => {
    const width = window.innerWidth;
    if (width === seen) return;
    seen = width;
    globals.requestAnimationFrame?.(() => {
      redrawnAt = width;
    });
  }).observe();
  const page = {
    evaluate: async <A>(run: (arg: A) => unknown, arg: A) => run(arg),
    setViewportSize: async (size: { height: number; width: number }) => {
      setTimeout(() => {
        setTimeout(() => {
          window.innerWidth = size.width;
          for (const observer of observers) {
            if (observer.observing) observer.callback();
          }
        }, 0);
      }, 0);
    },
  } as unknown as Page;

  await page.setViewportSize({ height: 900, width: 1440 });
  await resizeDrawn(page, 1440);
  expect(window.innerWidth, "resizeDrawn returned before the page drew the new width").toBe(1440);
  expect(redrawnAt, "resizeDrawn returned before the page's observer redrew for it").toBe(1440);
});
