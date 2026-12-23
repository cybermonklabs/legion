/** @stack real The Issues page reads the signed-in person's issues from Dispatch. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("opens the cross-project Issues table in board order and opens an issue from it", async ({
  browser,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const first = await createIssue({ project: "BB", title: "First on the board" });
  const second = await createIssue({ project: "AA", title: "Second on the board" });
  await patchIssue(second.key, { status: "todo" });
  const closed = await createIssue({ project: "BB", title: "Closed issue" });
  await patchIssue(closed.key, { status: "done" });

  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/issues");
    const table = page.getByRole("table", { name: "Issues across projects" });
    await expect(table).toBeVisible();
    await expect(table.locator('[data-list-part="issue-row"]')).toHaveText([
      new RegExp(`${first.key}.*First on the board`, "s"),
      new RegExp(`${second.key}.*Second on the board`, "s"),
    ]);
    await expect(table.getByRole("row", { name: `${closed.key} Closed issue` })).toHaveCount(0);
    await table.getByRole("link", { name: "Second on the board" }).click();
    await expect(page).toHaveURL(new RegExp(`/issues/${second.key}(?:/|$)`));
    await page.getByRole("link", { name: "Issues", exact: true }).click();
    await expect(page).toHaveURL(/\/issues$/);
    await expect(table.getByRole("row", { name: `${first.key} First on the board` })).toBeVisible();
  } finally {
    await context.close();
  }
});
