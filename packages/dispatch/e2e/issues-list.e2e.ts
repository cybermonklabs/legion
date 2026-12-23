/** @stack real The Issues page reads the signed-in person's issues from Dispatch. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("opens the cross-project Issues table in board order and opens an issue from it", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const second = await createIssue({ project: "AA", title: "Second on the board" });
  const first = await createIssue({ project: "BB", title: "First on the board" });
  await patchIssue(second.key, { status: "todo" });
  await patchIssue(first.key, { rank: { before: second.key } });
  const closed = await createIssue({ project: "BB", title: "Closed issue" });
  await patchIssue(closed.key, { status: "done" });

  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    const reads: URL[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname === "/api/v2/issues") reads.push(url);
    });
    await page.goto("/issues");
    const table = page.getByRole("table", { name: "Issues across projects" });
    await expect(table).toBeVisible();
    const rows = table.locator('[data-list-part="issue-row"]');
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toHaveAccessibleName(`${first.key} First on the board`);
    await expect(rows.nth(1)).toHaveAccessibleName(`${second.key} Second on the board`);
    await expect(rows.nth(0).getByRole("cell", { name: "BB", exact: true })).toBeVisible();
    await expect(rows.nth(1).getByRole("cell", { name: "AA", exact: true })).toBeVisible();
    expect(reads.map((url) => Object.fromEntries(url.searchParams))).toEqual([
      { limit: "100", open: "true", sort: "rank" },
    ]);
    await expect(table.getByRole("row", { name: `${closed.key} Closed issue` })).toHaveCount(0);
    await page.screenshot({ path: testInfo.outputPath("issues-list.png") });
    await table.getByRole("link", { name: `${second.key} Second on the board` }).click();
    await expect(page).toHaveURL(new RegExp(`/issues/${second.key}(?:/|$)`));
    await page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Issues\b/ })
      .click();
    await expect(page).toHaveURL(/\/issues$/);
    await expect(table.getByRole("row", { name: `${first.key} First on the board` })).toBeVisible();
  } finally {
    await context.close();
  }
});
