import type { Page } from "@playwright/test";

export async function pauseClock(page: Page, leadMs = 1000): Promise<void> {
  await page.clock.pauseAt((await page.evaluate(() => Date.now())) + leadMs);
}
