/** The width the Inbox page splits at, in a file that imports no runtime module, so
 *  `e2e/layout-routes.ts`, which the harness's own unit tests read without a browser, and the
 *  browser rows' own helpers (`e2e/inbox-pane.ts`) read the one rule. */
import type { Page } from "@playwright/test";

/** The width the Inbox page draws the list and the reading pane side by side from, and its phone
 *  layout below (`INBOX_PHONE_VIEWPORT_QUERY`): the page's one bar, and a reading view under one
 *  strip. */
export const SPLIT_WIDTH = 1024;

/** A window 2 px below the split width, inside the phone layout: where a row reads the phone
 *  layout at its widest. */
export const PHONE_LAYOUT_WIDTH = SPLIT_WIDTH - 2;

/** Whether this page is wide enough for the Inbox page's reading column; below it the Inbox
 *  draws its phone layout. */
export function hasReadingPane(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) >= SPLIT_WIDTH;
}

/** Whether the Inbox draws its phone layout, below the split width. */
export function isPhone(page: Page): boolean {
  return (page.viewportSize()?.width ?? SPLIT_WIDTH) < SPLIT_WIDTH;
}
