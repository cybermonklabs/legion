import type { Page } from "@playwright/test";

interface Place {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

export async function placeInPage(page: Page, { height, width, x, y }: Place): Promise<Place> {
  const scrolled = await page.evaluate(() => ({ x: window.scrollX, y: window.scrollY }));
  return { height, width, x: x + scrolled.x, y: y + scrolled.y };
}
