import type { Page } from "@playwright/test";

export const READING_PANE_WIDTH = 1280;

export function hasReadingPane(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) >= READING_PANE_WIDTH;
}

export const PHONE_WIDTH = 768;

export function isPhone(page: Page): boolean {
  return (page.viewportSize()?.width ?? PHONE_WIDTH) < PHONE_WIDTH;
}
