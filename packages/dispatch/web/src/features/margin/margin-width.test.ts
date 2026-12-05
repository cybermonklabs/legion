import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";
import {
  clampMarginWidth,
  MIN_MARGIN_WIDTH,
  maxDetailsWidth,
  useDetailsMaxWidth,
  useDetailsWidth,
} from "./margin-width";

test.each([
  [900, 384],
  [1280, 512],
  [1440, 672],
  [3840, 2304],
])("at %i px Details can resize from 280 px to %i px", (width, widest) => {
  const limit = maxDetailsWidth(width);
  expect(limit).toBe(widest);
  expect(clampMarginWidth(0, limit)).toBe(280);
  expect(clampMarginWidth(width, limit)).toBe(widest);
});

test("Details' cap never goes below its minimum", () => {
  expect(maxDetailsWidth(390)).toBe(MIN_MARGIN_WIDTH);
});

/** Sets `name` on `target` for one test, and gives back a function that puts it back. */
function withProperty(target: object, name: string, value: number): () => void {
  const own = Object.getOwnPropertyDescriptor(target, name);
  Object.defineProperty(target, name, { configurable: true, value });
  return () => {
    if (own === undefined) Reflect.deleteProperty(target, name);
    else Object.defineProperty(target, name, own);
  };
}

// A window that draws a classic scrollbar (Chromium on Linux and Windows) gives the page its
// client width, 15 px less than its inner width. Details' widest still leaves the page beside it
// 48rem (768 px) wide, so a drag never takes the page's inset down to 14 px (plan task B3).
test.each([1280, 1440])(
  "at %i px with a scrollbar, the widest Details leaves the page beside it 768 px wide",
  (width) => {
    const client = width - 15;
    const restoreInner = withProperty(window, "innerWidth", width);
    const restoreClient = withProperty(document.documentElement, "clientWidth", client);
    try {
      const widest = renderHook(() => useDetailsMaxWidth(true));
      const dragged = renderHook(() => useDetailsWidth(true, width));
      expect(client - widest.result.current).toBeGreaterThanOrEqual(768);
      expect(client - dragged.result.current).toBeGreaterThanOrEqual(768);
      widest.unmount();
      dragged.unmount();
    } finally {
      restoreClient();
      restoreInner();
    }
  }
);
