import type { Page } from "@playwright/test";

import { LIVE_SOCKET_SILENT_MS } from "../web/src/api/live-socket";

export const CLOCK_LEAD_MS = LIVE_SOCKET_SILENT_MS / 2;

export async function pauseClock(page: Page, leadMs = 1000): Promise<void> {
  await page.clock.pauseAt((await page.evaluate(() => Date.now())) + leadMs);
}
