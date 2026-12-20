/** The width the Inbox page draws its reading column from, in a file that imports no runtime
 *  module, so `e2e/layout-routes.ts`, which the harness's own unit tests read without a browser,
 *  and the browser rows' own helpers (`e2e/inbox-pane.ts`) read the one rule. */
import type { Page } from "@playwright/test";

/** The width the Inbox draws its reading column from (`READING_PANE_QUERY`, 80rem). */
export const READING_PANE_WIDTH = 1280;

/** Whether this page is wide enough for the Inbox page's reading column. */
export function hasReadingPane(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) >= READING_PANE_WIDTH;
}

/** The width below which the Inbox draws a phone's layout (`PHONE_VIEWPORT_QUERY`): the page's
 *  one bar, and a reading view under one strip. */
export const PHONE_WIDTH = 768;

/** Whether this page is a phone's, for the Inbox's phone layout. */
export function isPhone(page: Page): boolean {
  return (page.viewportSize()?.width ?? PHONE_WIDTH) < PHONE_WIDTH;
}
