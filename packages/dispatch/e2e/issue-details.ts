import type { Locator, Page } from "@playwright/test";

export function issueFootReferences(page: Page): Locator {
  return page.getByTestId("issue-foot-references");
}
