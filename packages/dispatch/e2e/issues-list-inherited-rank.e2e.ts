/** @stack real Dispatch supplies both the board order and the inherited rank source. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";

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

  await page.goto("/issues");
  const response = await page.evaluate(
    async (issues) => {
      const answer = await fetch("/api/v2/delivery-rank", {
        body: JSON.stringify({ issues }),
        headers: { "Content-Type": "application/json" },
        method: "POST",
      });
      return { status: answer.status, body: await answer.json() };
    },
    [lender.key, middle.key, blocker.key]
  );
  expect(response.status, JSON.stringify(response.body)).toBe(200);
  const rank = response.body;
  expect(rank.order).toContainEqual(
    expect.objectContaining({
      inherits: true,
      issue: blocker.key,
      rank_chain: [{ issue: lender.key, blocked_by: blocker.key }],
      rank_source: lender.key,
    })
  );

  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator('[data-list-part="issue-row"]');
  await expect(rows.nth(0)).toHaveAccessibleName(`${lender.key} Launch report`);
  await expect(rows.nth(1)).toHaveAccessibleName(`${middle.key} Other work`);
  await expect(rows.nth(2)).toHaveAccessibleName(`${blocker.key} Prepare inputs`);
  await expect(rows.nth(2).getByText(/ranked by/i)).toBeVisible();
  const rankSource = rows.nth(2).getByRole("link", { name: lender.key, exact: true });
  await expect(rankSource).toHaveAttribute("href", `/issues/${lender.key}`);
  await expect(
    rows.nth(2).getByRole("button", { name: /^Priority of / })
  ).toHaveAccessibleDescription(/does not order delivery rank/);

  await patchIssue(lender.key, { blocked_by: [] });
  await expect(rows.nth(2).getByText("Own delivery rank")).toBeVisible();
  await expect(rankSource).toHaveCount(0);
  await expect(rows.nth(2)).toHaveAccessibleName(`${blocker.key} Prepare inputs`);
});
