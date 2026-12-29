import type { Page } from "@playwright/test";

export const SPLIT_WIDTH = 1024;

export const PHONE_LAYOUT_WIDTH = SPLIT_WIDTH - 1;

export function hasReadingPane(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) >= SPLIT_WIDTH;
}

export function hasItemStrip(page: Page): boolean {
  return (page.viewportSize()?.width ?? SPLIT_WIDTH) < 1280;
}

export function isPhone(page: Page): boolean {
  return (page.viewportSize()?.width ?? SPLIT_WIDTH) < SPLIT_WIDTH;
}
