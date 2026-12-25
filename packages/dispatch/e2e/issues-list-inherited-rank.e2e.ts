/** @stack real Dispatch supplies the board order and the inherited rank source. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";

// SLOW(>=2s): seeds two projects and three issues, enables the preview, and reloads after clearing a blocker.
test("an issue keeps its board place and links to the issue that lends it delivery rank", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const lender = await createIssue({ project: "AA", title: "Launch report", priority: 1 });
  const middle = await createIssue({ project: "AA", title: "Other work", priority: 2 });
  const blocker = await createIssue({ project: "BB", title: "Prepare inputs", priority: 2 });
  for (const issue of [lender, middle, blocker]) {
    await patchIssue(issue.key, { status: "todo" });
  }
  await patchIssue(blocker.key, { rank: { after: middle.key } });
  await patchIssue(lender.key, { blocked_by: [blocker.key] });

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
  const rankRead = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v2/delivery-rank"
  );
  await page.goto("/issues");
  const response = await rankRead;
  expect(response.status()).toBe(200);
  expect(response.request().postDataJSON()).toEqual({
    issues: [lender.key, middle.key, blocker.key].sort(),
  });
  const rank = await response.json();
  expect(rank.order).toContainEqual(
    expect.objectContaining({
      inherits: true,
      issue: blocker.key,
      rank_chain: [{ issue: lender.key, blocked_by: blocker.key }],
      rank_source: lender.key,
    })
  );

  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toHaveAccessibleName(`${lender.key} Launch report`);
  await expect(rows.nth(1)).toHaveAccessibleName(`${middle.key} Other work`);
  const blockerRow = rows.nth(2);
  await expect(blockerRow).toHaveAccessibleName(`${blocker.key} Prepare inputs`);
  const title = blockerRow.getByRole("cell").filter({ hasText: "Prepare inputs" });
  await expect(title.getByText(/^Ranked by/)).toBeVisible();
  const rankSource = title.getByRole("link", { name: lender.key, exact: true });
  await expect(rankSource).toHaveAttribute("href", `/issues/${lender.key}`);

  await patchIssue(lender.key, { blocked_by: [] });
  await page.reload();
  await expect(title.getByText("Own delivery rank", { exact: true })).toBeVisible();
  await expect(rankSource).toHaveCount(0);
  await expect(blockerRow).toHaveAccessibleName(`${blocker.key} Prepare inputs`);
});
