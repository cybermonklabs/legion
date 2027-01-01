/** The two issue pages that draw an issue's Threads: today's page, whose Threads tab sits behind
 *  `?threads=1`, and the new issue page (the outline), which draws the same component in its
 *  Threads view. A browser row that runs on both takes the page as its parameter. The locators
 *  below find the parts of that one component on either page. */

import { type BrowserContext, expect, type Locator, type Page } from "@playwright/test";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { openFilterPanel } from "./filters";
import { replyRowId } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";

export type IssuePageName = "today's page" | "the new page";

export const ISSUE_PAGES: readonly IssuePageName[] = ["today's page", "the new page"];

export const NEW_THREAD = "New thread";

export const BACK_TO_THREADS = "Back to the issue's threads";

export type ThreadKind = "Comment" | "Message";

export async function chooseIssuePage(
  context: BrowserContext,
  login: string,
  issuePage: IssuePageName
): Promise<void> {
  if (issuePage === "the new page") await withIssuePage(context, login);
}

export function threadsAt(key: string, record?: string): string {
  return `${buildIssuePath({ key, kind: "threads", record })}?threads=1`;
}

export function threadsBox(page: Page): Locator {
  return page.locator("[data-issue-threads]");
}

export function threadsHead(page: Page): Locator {
  return threadsBox(page).locator("[data-issue-threads-head]");
}

export function threadsList(page: Page): Locator {
  return threadsBox(page).getByRole("list", { name: "Threads" });
}

export function threadRowKey(threadId: string, seeded?: { readonly ask: string }): string {
  return threadId === seeded?.ask ? threadId : replyRowId(threadId);
}

export function threadRow(
  page: Page,
  threadId: string,
  seeded?: { readonly ask: string }
): Locator {
  return threadsList(page).locator(`[data-inbox-row="${threadRowKey(threadId, seeded)}"]`);
}

export function threadsMore(page: Page): Locator {
  return threadsBox(page).locator("[data-issue-threads-more]");
}

export function threadPane(page: Page): Locator {
  return threadsBox(page).locator("[data-testid='inbox-pane']");
}

export function openedThread(page: Page, id: string): Locator {
  return threadPane(page).locator(
    `[data-inbox-thread-turn="${id}"], article[data-ask-card="${id}"]`
  );
}

export function threadReplyBox(page: Page): Locator {
  return threadPane(page).getByRole("textbox", { name: "Reply" });
}

export function newThreadButton(page: Page): Locator {
  return threadsHead(page).getByRole("button", { exact: true, name: NEW_THREAD });
}

export function newThreadPane(page: Page): Locator {
  return threadsBox(page).locator("[data-issue-threads-new]");
}

export function threadKind(page: Page, kind: ThreadKind): Locator {
  return newThreadPane(page)
    .getByRole("group", { name: "Kind of thread" })
    .getByRole("button", { exact: true, name: kind });
}

export function backToThreads(page: Page): Locator {
  return page.getByRole("button", { exact: true, name: BACK_TO_THREADS });
}

export function threadsSection(page: Page, name: RegExp | string): Locator {
  return threadsHead(page)
    .getByRole("group", { name: "Threads section" })
    .getByRole("button", typeof name === "string" ? { exact: true, name } : { name });
}

export async function dockDetails(page: Page, issuePage: IssuePageName): Promise<void> {
  if (issuePage !== "the new page") return;
  const shell = page.getByTestId("desktop-margin-shell");
  if (await shell.isVisible()) return;
  await page.keyboard.press("Shift+M");
  await shell.waitFor({ state: "visible" });
}

export async function showSidebar(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    (key) => localStorage.setItem(key, "shown"),
    `dispatch.shell.sidebar:${login}`
  );
}

export function threadPaneNote(page: Page): Locator {
  return threadsBox(page).locator("[data-issue-threads-pane-note]");
}

export async function pickThreadsSection(page: Page, name: RegExp | string): Promise<void> {
  const inHead = threadsSection(page, name);
  if ((await inHead.count()) > 0) {
    await inHead.click();
    await expect(inHead).toHaveAttribute("aria-pressed", "true");
    return;
  }
  const panel = await openFilterPanel(page, threadsHead(page));
  const inPanel = panel
    .getByRole("group", { name: "Threads section" })
    .getByRole("button", typeof name === "string" ? { exact: true, name } : { name });
  await inPanel.click();
  await expect(inPanel).toHaveAttribute("aria-pressed", "true");
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
}
