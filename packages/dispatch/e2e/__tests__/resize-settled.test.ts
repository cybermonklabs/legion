import { afterEach, expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import { resizeTo } from "../frames";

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
