import { type BrowserContext, expect, type Locator, type Page } from "@playwright/test";

function storeScript(
  key: string,
  value: string,
  { unlessStored }: { unlessStored: boolean }
): string {
  const [name, stored] = [JSON.stringify(key), JSON.stringify(value)];
  const store = `window.localStorage.setItem(${name}, ${stored});`;
  const guarded = unlessStored
    ? `if (window.localStorage.getItem(${name}) === null) ${store}`
    : store;
  return `try { ${guarded} } catch {}`;
}

export async function withIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    storeScript(`dispatch.issue.page:${login.toLowerCase()}`, "outline", { unlessStored: false })
  );
}

export type IssuePageStart = "nothing stored" | "today";

export async function keepTodaysIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    storeScript(`dispatch.issue.page:${login.toLowerCase()}`, "tabs", { unlessStored: true })
  );
}

export async function withDetailsShut(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    storeScript(`dispatch.issue.drawer:${login.toLowerCase()}`, "shut", { unlessStored: true })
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
  if (!(await details.isVisible())) await page.keyboard.press("Shift+M");
  await expect(details, "Details is not open").toBeVisible();
  return details;
}
