import { expect, test } from "@playwright/test";
import { measureTargets, openControls, pointers } from "./rows";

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
