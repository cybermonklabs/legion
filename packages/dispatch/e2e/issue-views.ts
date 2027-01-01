import { expect, type Locator, type Page } from "@playwright/test";

export type IssueView = "All" | "Spec" | "Verification" | "Plan" | "Decisions";

const PANELS: Readonly<Record<IssueView, string>> = {
  All: "#issue-everything-panel",
  Decisions: "#issue-decisions-panel",
  Plan: "#issue-plan-panel",
  Spec: "#issue-spec-panel",
  Verification: "#issue-verification-panel",
};

export function viewButton(page: Page, view: IssueView): Locator {
  return page
    .getByRole("group", { exact: true, name: "View" })
    .getByRole("button", { exact: true, name: view });
}

export function viewRow(page: Page): Locator {
  return page.getByRole("group", { exact: true, name: "View" }).locator("xpath=..");
}

export function viewPanel(page: Page, view: IssueView): Locator {
  return page.locator(PANELS[view]);
}

export async function expectView(page: Page, view: IssueView): Promise<void> {
  await expect(page.getByRole("tab", { exact: true, name: "Conversation" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(viewButton(page, view)).toHaveAttribute("aria-pressed", "true");
}

export async function openView(page: Page, view: IssueView): Promise<void> {
  const tab = page.getByRole("tab", { exact: true, name: "Conversation" });
  if ((await tab.getAttribute("aria-selected")) !== "true") await tab.click();
  const button = viewButton(page, view);
  if ((await button.getAttribute("aria-pressed")) !== "true") await button.click();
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
