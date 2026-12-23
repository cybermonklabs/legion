import { expect, type Page } from "@playwright/test";

export async function openIssue(page: Page, issueKey: string, title: string): Promise<void> {
  await page.goto(`/issues/${issueKey}`);
  await expect(
    page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title })
  ).toBeVisible();
  await page.locator("body").focus();
}

export async function modKey(page: Page): Promise<"Control" | "Meta"> {
  // One read is the answer: a context's user agent is set before the page loads and never changes.
  return (await page.evaluate(() => navigator.userAgent.includes("Mac"))) ? "Meta" : "Control";
}
