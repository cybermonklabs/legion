import { expect, type Locator, type Page } from "@playwright/test";

import { buildIssuePath } from "../web/src/features/refs/page-routes";

/** A tab of the issue page's one row that holds the conversation or a document drawn from it. */
export type IssueView = "Conversation" | "Spec" | "Verification" | "Decisions" | "Plan";

export function issueTabList(page: Page): Locator {
  return page.getByRole("tablist", { exact: true, name: "Issue detail" });
}

export function threadsAt(key: string, record?: string): string {
  return `${buildIssuePath({ key, kind: "threads", record })}?threads=1`;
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
