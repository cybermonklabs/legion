/** The read marks the Inbox's thread rows write, held for the real-stack rows whose subject is
 *  not the mark. Its own module, which only real-stack spec files import, because it answers the
 *  routes itself: a stubbed row takes every answer from the builders' fixture
 *  (`e2e/stub/answers/`, inventory test row 2), and leaves a mark it claims nothing of
 *  unanswered there. */
import type { Locator, Page } from "@playwright/test";

import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";

/**
 * Holds every read mark the page writes - a thread's and an Agent row's session state - so a
 * thread drawn for a second keeps saying what it has that the reader has not read, and the fold
 * under it stays where the row put it. The marks themselves are the subject of
 * `inbox-read-state.e2e.ts` and `keyboard-inbox.e2e.ts`, not of the specs that hold them.
 */
export async function holdReadMarks(page: Page): Promise<void> {
  for (const pattern of ["**/api/v1/me/threads/*/read", "**/api/v1/me/agents/*/state"]) {
    await page.route(pattern, (route) =>
      route.request().method() === "GET"
        ? route.fallback()
        : route.fulfill({
            body: '{"code":"TEST_REFUSED","error":"test refusal"}',
            contentType: "application/json",
            status: 503,
          })
    );
  }
}

/** Opens the Inbox with the page's read marks held (`holdReadMarks`), and selects the Reply row
 *  of the thread `threadId` roots: its reading pane. */
export async function openThread(page: Page, threadId: string): Promise<Locator> {
  await holdReadMarks(page);
  await page.goto("/");
  await selectRow(page, replyRowId(threadId));
  return inboxPane(page);
}
