import { expect, type Page } from "@playwright/test";

export const LARGE_FONT = 20;

export const XL = 80;

export async function setDefaultFont(page: Page, px: number): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: px } });
  await expectRootFont(page, px);
}

export async function expectRootFont(page: Page, px: number): Promise<void> {
  await expect
    .poll(() => page.evaluate(() => getComputedStyle(document.documentElement).fontSize), {
      message: "the root's font size",
    })
    .toBe(`${px}px`);
}
