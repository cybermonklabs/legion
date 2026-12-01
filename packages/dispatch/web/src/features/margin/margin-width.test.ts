import { expect, test } from "bun:test";
import { clampMarginWidth, MIN_MARGIN_WIDTH, maxDetailsWidth } from "./margin-width";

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
