import { expect, type Locator, type Page } from "@playwright/test";

import { type ClickBounds, clickBounds, setExpanded, settledState } from "./settled";

export function issueDetailsButton(page: Page): Locator {
  return page.getByTestId("issue-header").getByRole("button", { exact: true, name: "Details" });
}

export async function openIssueDetails(
  page: Page,
  bounds: ClickBounds = clickBounds
): Promise<Locator> {
  const button = issueDetailsButton(page);
  await setExpanded("the issue header's Details", button, "open", button, bounds);
  const panel = page.getByTestId("issue-header").getByTestId("issue-details");
  await expect(panel).toBeVisible();
  return panel;
}

export function issueDetailsRow(page: Page, id: string): Locator {
  return page.getByTestId("issue-header").getByTestId(`issue-details-${id}`);
}

export function issueSidebar(page: Page): Locator {
  return page.locator("[data-issue-sidebar]");
}

export function issueSidebarFold(page: Page): Locator {
  return page.locator("[data-sidebar-fold] > button[aria-controls]");
}

export async function openIssueProperties(page: Page, bounds: ClickBounds = clickBounds): Promise<Locator> {
  const panel = issueSidebar(page);
  const button = issueSidebarFold(page);
  const state = await settledState("Issue properties", [
    ["folded", button.and(page.locator('[aria-expanded="false"]'))],
    ["open", panel],
  ]);
  if (state === "folded") {
    await setExpanded("Issue properties", button, "open", button, bounds);
  }
  await expect(panel).toBeVisible();
  return panel;
}
