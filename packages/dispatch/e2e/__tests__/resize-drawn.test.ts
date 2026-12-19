import { afterEach, expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import { resizeDrawn } from "../layout-check";

// Like e2e/__tests__/resize-settled.test.ts, this file drives a helper of the suite through a
// stand-in for the part of a page the helper touches, so it starts no browser. A layout row that
// reads a wide width by resizing the page it read at the width before (`checkLayout`, a
// `reuseWide` route) reads it only once the page has drawn the resize (`resizeDrawn`): the
// rendering step at the new width, which runs the page's size observers, and the animation frame
// after it, which runs the frame callbacks they queued. The stand-in page's size observer redraws
// in the frame after it sees a new width, as a page whose layout reads its own width does, and its
// rendering step and frames come in tasks of their own after the resize, as a browser's do.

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
  // Frame callbacks in the order they were asked for, run in a task of their own.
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
  // Size observers in the order they were made, each called once as it starts to observe and then
  // in each rendering step that draws a new width, as the browser calls them.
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
  // The page's own observer, made as the page loads: it redraws in the frame after it sees the
  // window at a new width.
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
      // The rendering step that draws the new width, two tasks after the resize is asked for.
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
