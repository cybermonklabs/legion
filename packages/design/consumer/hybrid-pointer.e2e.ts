import { expect, test } from "@playwright/test";
import { measureTargets, openControls, pointers } from "./rows";

// Review Focus 3 of INFRA-8370's plan: a laptop with a fine primary pointer and a touch screen.
// `hasTouch` makes the primary pointer coarse in both engines, so this file launches Chromium
// with Blink's pointer settings instead. Launch options force a worker of their own, so the row
// has a file of its own.

test.skip(
  ({ browserName }) => browserName !== "chromium",
  "only Chromium can report a fine primary pointer beside a coarse one"
);
test.use({
  launchOptions: {
    args: [
      "--blink-settings=primaryPointerType=4,availablePointerTypes=6,primaryHoverType=2,availableHoverTypes=3",
    ],
  },
});

test("fine pointer with touch keeps 28 px faces and 44 px targets", async ({ page }) => {
  await openControls(page, 1440);
  const media = await pointers(page);
  expect(media.fine, "UNKNOWN: (pointer: fine) does not match").toBe(true);
  expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
  await measureTargets(page);
});
