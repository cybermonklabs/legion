import { expect, type Page } from "@playwright/test";

/** Checks the two media queries that enable the phone stylesheet rules. */
export async function expectPhone(page: Page): Promise<void> {
  const media = await page.evaluate(() => ({
    coarse: matchMedia("(any-pointer: coarse)").matches,
    narrow: matchMedia("(width < 80rem)").matches,
  }));
  expect(media.coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
  expect(media.narrow, "UNKNOWN: (width < 80rem) does not match").toBe(true);
}
