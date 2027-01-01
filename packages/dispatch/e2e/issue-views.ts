import { expect, type Locator, type Page } from "@playwright/test";

import { nextFrames } from "./frames";

/** A tab of the issue page's one row that holds the conversation or a document drawn from it. */
export type IssueView = "Conversation" | "Spec" | "Verification" | "Decisions" | "Plan";

export function issueTabList(page: Page): Locator {
  return page.getByRole("tablist", { exact: true, name: "Issue detail" });
}

export function viewTab(page: Page, view: IssueView): Locator {
  return issueTabList(page).getByRole("tab", { exact: true, name: view });
}

export function viewPanel(page: Page, view: IssueView): Locator {
  return page.locator(`#issue-${view.toLowerCase()}-panel`);
}

export async function expectView(page: Page, view: IssueView): Promise<void> {
  await expect(viewTab(page, view)).toHaveAttribute("aria-selected", "true");
}

/** The open tab of the new page's row, drawn in the row or named by the row's menu. */
export async function expectOpenTab(page: Page, name: string): Promise<void> {
  const row = page.getByTestId("issue-tabs");
  const words = new RegExp(`^${name}(?:\\s*\\d+)?$`, "u");
  await expect(
    row
      .getByRole("tab", { name: words, selected: true })
      .or(row.getByRole("button", { name: words }))
      .filter({ visible: true }),
    `${name} is not the open tab`
  ).toHaveCount(1);
}

export async function openView(page: Page, view: IssueView): Promise<void> {
  const tab = viewTab(page, view);
  if ((await tab.getAttribute("aria-selected")) !== "true") await tab.click();
}

export function planRows(page: Page): Locator {
  return page.locator('[data-tree-view="plan"] [data-view-requirement]');
}

export function writtenPlanStep(page: Page, words: string): Locator {
  return viewPanel(page, "Plan")
    .getByTestId("plan-tab")
    .getByRole("textbox", { name: "Document editor" })
    .getByText(words, { exact: true });
}

/** The address, the steps of the history and the place read, once two frames read the same. */
export async function settledPlace(
  page: Page
): Promise<{ address: string; steps: number; y: number }> {
  const read = () =>
    page.evaluate(() => ({
      address: location.pathname + location.search + location.hash,
      steps: history.length,
      y: Math.round(window.scrollY),
    }));
  let now = await read();
  await expect(async () => {
    now = await read();
    await nextFrames(page);
    expect(await read()).toEqual(now);
  }).toPass();
  return now;
}
