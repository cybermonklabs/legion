/** The two issue pages that draw an issue's Threads: today's page, whose Threads tab sits behind
 *  `?threads=1`, and the new issue page (the outline), which draws the same component in its
 *  Threads view. A browser row that runs on both takes the page as its parameter. */

import type { BrowserContext, Locator, Page } from "@playwright/test";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { withIssuePage } from "./issue-page-option";
import { pressThreads } from "./issue-page-threads";

export type IssuePageName = "today's page" | "the new page";

export const ISSUE_PAGES: readonly IssuePageName[] = ["today's page", "the new page"];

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

export async function pressThreadsControl(page: Page, issuePage: IssuePageName): Promise<void> {
  if (issuePage === "the new page") {
    await pressThreads(page);
    return;
  }
  await page
    .getByRole("tablist", { name: "Issue detail" })
    .getByRole("tab", { name: "Threads" })
    .click();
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
