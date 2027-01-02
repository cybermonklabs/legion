import { expect, type Locator, type Page } from "@playwright/test";

import { type ClickBounds, clickBounds, setExpanded } from "./settled";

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

export function issueFootReferences(page: Page): Locator {
  return page.getByTestId("issue-foot-references");
}

export function issueDetailsRow(page: Page, id: string): Locator {
  return page.getByTestId("issue-header").getByTestId(`issue-details-${id}`);
}
