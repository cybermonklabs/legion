import { expect, type Page } from "@playwright/test";

export async function openIssue(page: Page, key: string, title: string): Promise<void> {
  await page.goto(`/issues/${key}`);
  await expect(
    page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title })
  ).toBeVisible();
  await page.locator("body").focus();
}

export function onBody(page: Page): Promise<boolean> {
  return page.evaluate(() => document.activeElement === document.body);
}
