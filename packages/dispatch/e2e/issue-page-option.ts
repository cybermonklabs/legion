import { type BrowserContext, expect, type Locator, type Page } from "@playwright/test";

export async function withIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        window.localStorage.setItem(key, "outline");
      } catch {}
    },
    { key: `dispatch.issue.page:${login.toLowerCase()}` }
  );
}

export type IssuePageStart = "nothing stored" | "today";

export async function keepTodaysIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        if (window.localStorage.getItem(key) === null) window.localStorage.setItem(key, "tabs");
      } catch {}
    },
    { key: `dispatch.issue.page:${login.toLowerCase()}` }
  );
}

export async function withDetailsShut(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        if (window.localStorage.getItem(key) === null) window.localStorage.setItem(key, "shut");
      } catch {}
    },
    { key: `dispatch.issue.drawer:${login.toLowerCase()}` }
  );
}

export const DOCKED_DETAILS_WIDTH = 1280;

export async function openDetailsDrawer(page: Page): Promise<Locator> {
  const details = page.getByTestId("desktop-margin-shell");
  if ((page.viewportSize()?.width ?? 0) >= DOCKED_DETAILS_WIDTH) {
    await expect(
      page.locator("[data-details-dock] aside[data-details]"),
      "the page's dock does not hold Details"
    ).toHaveCount(1);
  }
  await expect(
    page.getByTestId("issue-details-control"),
    "the head draws no Details control"
  ).toBeVisible();
  await expect(async () => {
    if (!(await details.isVisible())) await page.keyboard.press("Shift+M");
    await expect(details, "Details is not open").toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 15_000 });
  return details;
}
