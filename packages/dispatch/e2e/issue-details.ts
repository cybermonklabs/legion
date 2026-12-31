import { expect, type Locator, type Page } from "@playwright/test";

import { type ClickBounds, clickBounds, setExpanded } from "./settled";

export function issueSidebar(page: Page): Locator {
  return page.locator("[data-issue-sidebar]");
}

export function issueReferencedBy(page: Page): Locator {
  return page.locator("[data-issue-references]");
}

export function issueSidebarFold(page: Page): Locator {
  return page.locator("[data-sidebar-fold] > button[aria-controls]");
}

export async function openIssueDetails(
  page: Page,
  bounds: ClickBounds = clickBounds
): Promise<Locator> {
  const panel = issueSidebar(page);
  await expect(panel).toBeAttached();
  const button = issueSidebarFold(page);
  if (await button.count()) await setExpanded("Issue properties", button, "open", button, bounds);
  await expect(panel).toBeVisible();
  return panel;
}

const ROW_LABELS: Readonly<Record<string, string>> = {
  advances: "Advances",
  assignee: "Assignee",
  claim: "Claimed by",
  components: "Components",
  "due-date": "Due date",
  links: "Links",
  "opened-by": "Opened by",
  parent: "Parent",
  "pull-requests": "Pull requests",
  repository: "Repository",
  route: "Messages go to",
};

export function issueDetailsRow(page: Page, id: string): Locator {
  const label = ROW_LABELS[id];
  if (!label) throw new Error(`No sidebar row for ${id}`);
  return issueSidebar(page).locator(`[data-sidebar-row="${label}"]`);
}

export function agentsFollowing(page: Page, count: number): Locator {
  return page.locator("[data-issue-more-menu]").getByRole("button", {
    name: `Agents following ${count}`,
  });
}

export async function openAgentsFollowing(page: Page, count: number): Promise<Locator> {
  await page.getByTestId("issue-header").getByRole("button", { exact: true, name: "More" }).click();
  await agentsFollowing(page, count).click();
  return page.getByRole("region", { name: "Subscribed agents" });
}
