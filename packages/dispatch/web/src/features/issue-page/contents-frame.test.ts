import { expect, test } from "bun:test";

import { paneFit } from "./contents-frame";

/**
 * The Contents pane's width and where it gives way (design part 3): 25 % of the window within 280
 * and 420 px, 280 px while Details is open, standing while the content column beside it keeps at
 * least 600 px of the window less the 56 px rail, the page's 28 px inset at each side, the 28 px
 * between the pane and the column, and Details' width.
 */

test("the pane is 25 % of the window within 280 and 420 px, and 280 px while Details is open", () => {
  expect([1024, 1440, 1680, 1920, 3840].map((width) => paneFit(width, 0).width)).toEqual([
    280, 360, 420, 420, 420,
  ]);
  expect([1440, 1920, 3840].map((width) => paneFit(width, 384).width)).toEqual([280, 280, 280]);
});

// With Details at its default 384 px the pane gives way below 1404 px, where the column would
// keep less than 600 px; a wider Details takes it away sooner.
test("the pane gives way while the column beside it would keep less than 600 px", () => {
  expect(paneFit(1024, 0).stands).toBe(true);
  expect(paneFit(1024, 384).stands).toBe(false);
  expect(paneFit(1403, 384).stands).toBe(false);
  expect(paneFit(1404, 384).stands).toBe(true);
  expect(paneFit(1440, 480).stands).toBe(false);
});
