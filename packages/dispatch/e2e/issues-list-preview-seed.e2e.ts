/** @stack real The local preview seed supplies real issues, relationships, and pins. */
import { createProject } from "./api";
import { seedIssuesAcross } from "./issues-across-seed";
import { expect, test } from "./test";

test("the List preview seed supplies a second page and visibly linked work", async ({ page }) => {
  await Promise.all([
    createProject({ key: "CORE", name: "Core" }),
    createProject({ key: "OPS", name: "Ops" }),
  ]);
  await seedIssuesAcross(AbortSignal.timeout(15_000));
  await page.goto("/issues");
  await expect(page.getByText("Showing 100 of 120 issues in board order.")).toBeVisible();
  await expect(
    page.getByRole("row", { name: /Release the cross-project dashboard/ })
  ).toBeVisible();
  await page.getByRole("button", { name: "Pinned", exact: true }).click();
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator('[data-list-part="issue-row"]');
  await expect(rows).toHaveCount(2);
  await expect(rows.filter({ hasText: "Index issue titles" })).toBeVisible();
  await expect(rows.filter({ hasText: "Release the cross-project dashboard" })).toBeVisible();
});
