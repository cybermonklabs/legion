import { afterEach, expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import { resizeTo } from "../frames";

// Like e2e/__tests__/traffic.test.ts, this file drives a helper of the suite through a stand-in
// for the part of a page the helper touches, so it starts no browser. A walk of the new issue
// page's widths reaches a width on one side of every breakpoint by a resize (`resizeTo`, through
// `openAt`), and reads the page only once the resize has settled (`resizeSettled`): four frames
// after the first frame that draws the new width, the latest frame the labels' walk reads a width
// at. The rows of the four issue-page files pass on a quick machine with that wait taken out, so
// this row holds the wait itself. The stand-in window draws the new width two frames after the
// resize is asked for, as a browser can.

/** The frames the stand-in window has drawn, and the frame it draws the resized width in. */
let drawn = 0;
let drawsWidthAt = Number.POSITIVE_INFINITY;
const globals = globalThis as unknown as {
  requestAnimationFrame?: (callback: (time: number) => void) => number;
  window?: { innerWidth: number };
};
const saved = { requestAnimationFrame: globals.requestAnimationFrame, window: globals.window };

afterEach(() => {
  globals.requestAnimationFrame = saved.requestAnimationFrame;
  globals.window = saved.window;
});

test("resizeTo returns only once four frames have passed since the first frame that draws the new width", async () => {
  drawn = 0;
  drawsWidthAt = Number.POSITIVE_INFINITY;
  const window = { innerWidth: 1440 };
  let width = 1440;
  globals.window = window;
  globals.requestAnimationFrame = (callback) => {
    drawn += 1;
    if (drawn >= drawsWidthAt) window.innerWidth = width;
    queueMicrotask(() => callback(drawn * 16));
    return drawn;
  };
  const page = {
    evaluate: async <A>(run: (arg: A) => unknown, arg: A) => run(arg),
    setViewportSize: async (size: { height: number; width: number }) => {
      width = size.width;
      drawsWidthAt = drawn + 2;
    },
  } as unknown as Page;

  await resizeTo(page, { height: 900, width: 1300 });
  expect(window.innerWidth, "the resize returned before a frame drew the new width").toBe(1300);
  expect(
    drawn,
    "the resize returned before four frames after the one that drew the new width"
  ).toBe(6);
});
