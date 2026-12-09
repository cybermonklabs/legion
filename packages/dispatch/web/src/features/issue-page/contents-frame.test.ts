import { expect, test } from "bun:test";

import { computeContentsPaneFit } from "./page-frame";

/**
 * How the Contents pane fits the body frame B (`computeContentsPaneFit`, which
 * `contents-frame.tsx`'s pane, the view row's Outline control and the body frame's row read
 * through `useContentsPaneFit`): a quarter of B, held to 280-420 px, standing beside the column
 * from a B of 64rem where the column keeps 600 px. At the default font size the 64rem gate opens
 * only where the column already keeps 640 px, so the 600 px floor binds only at a smaller root
 * font, which these rows give the pure function directly. The browser proof of the pane on the
 * page is the layout layer's (`e2e/layout-proof.ts`).
 */

/** The rail's room and the page's inset on each side from a P of 48rem, at the default font. */
const RAIL = 56;
const INSET = 24;

/** The pane's fit on a B `frameWidth` px wide beside the 56 px rail and the 24 px inset, at a
 *  root font size of `remPx`. */
function fitOn(frameWidth: number, remPx = 16) {
  return computeContentsPaneFit({ frameWidth, insetPx: INSET, railWidth: RAIL, remPx });
}

test("the pane takes a quarter of the body frame, rounded", () => {
  expect(fitOn(1440)).toEqual({ stands: true, width: 360 });
  expect(fitOn(1442).width, "a quarter of 1442 px is 360.5 px").toBe(361);
  expect(fitOn(1124).width).toBe(281);
  expect(fitOn(1600).width).toBe(400);
});

test("the pane is never narrower than 280 px", () => {
  expect(fitOn(1117).width, "a quarter of 1117 px rounds to 279 px").toBe(280);
  expect(fitOn(1088)).toEqual({ stands: true, width: 280 });
  expect(fitOn(1024).width).toBe(280);
  expect(fitOn(390).width).toBe(280);
});

test("the pane is never wider than 420 px", () => {
  expect(fitOn(1680).width).toBe(420);
  expect(fitOn(1682).width, "a quarter of 1682 px rounds to 421 px").toBe(420);
  expect(fitOn(2176)).toEqual({ stands: true, width: 420 });
  expect(fitOn(3456).width).toBe(420);
});

test("at the default font size the pane stands from a body frame of 64rem, 1024 px", () => {
  // Below the gate the column would keep 1023 - 56 - 2 * 24 - 280 = 639 px: the gate alone
  // refuses the pane there.
  expect(fitOn(1023)).toEqual({ stands: false, width: 280 });
  expect(fitOn(1024)).toEqual({ stands: true, width: 280 });
  expect(fitOn(900).stands).toBe(false);
  expect(fitOn(384).stands).toBe(false);
});

test("the gate follows the root font size: 64rem is 1280 px at a 20 px root", () => {
  expect(fitOn(1279, 20).stands).toBe(false);
  expect(fitOn(1280, 20)).toEqual({ stands: true, width: 320 });
});

test("where the gate is open the pane stands only while the column keeps 600 px", () => {
  // At a 15 px root the gate opens at 960 px, so at 984 and 983 px the floor alone decides: the
  // 280 px pane leaves 984 - 56 - 2 * 24 - 280 = 600 px, and one pixel less at 983 px.
  expect(984 >= 64 * 15 && 983 >= 64 * 15, "the gate is open at both widths").toBe(true);
  expect(fitOn(984, 15)).toEqual({ stands: true, width: 280 });
  expect(fitOn(983, 15)).toEqual({ stands: false, width: 280 });
});

test("the rail is deducted once and the inset once on each side", () => {
  // 984 px at a 15 px root leaves the column exactly 600 px; one more pixel of rail, or half a
  // pixel more of inset on each side, leaves it 599.
  const fit = (railWidth: number, insetPx: number) =>
    computeContentsPaneFit({ frameWidth: 984, insetPx, railWidth, remPx: 15 }).stands;
  expect(fit(RAIL, INSET)).toBe(true);
  expect(fit(RAIL + 1, INSET)).toBe(false);
  expect(fit(RAIL, INSET + 0.5)).toBe(false);
});
