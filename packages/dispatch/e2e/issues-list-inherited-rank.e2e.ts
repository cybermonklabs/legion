/** @stack real Dispatch supplies the board order and the inherited rank source. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, type Page, test } from "./test";

async function seedInheritedRank() {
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
  return { lender, middle, blocker };
}

async function enableIssuesAcross(page: Page): Promise<void> {
  await page.goto("/settings");
  const preview = page.getByRole("region", { name: "Preview" });
  await preview.getByText("Issues across projects", { exact: true }).click();
  await expect(
    preview.getByRole("checkbox", { exact: true, name: "Issues across projects" })
  ).toBeChecked();
}

// SLOW(>=2s): seeds two projects and three issues, enables the preview, and reloads after clearing a blocker.
test("an issue keeps its board place and links to the issue that lends it delivery rank", async ({
  page,
}) => {
  const { lender, middle, blocker } = await seedInheritedRank();
  await page.setViewportSize({ width: 1440, height: 900 });
  await enableIssuesAcross(page);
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

// SLOW(>=2s): seeds two projects and three issues, enables the preview, and waits for the rank mark.
test("at 390 px the inherited rank mark stays in view and the issue keeps its board place @phone @phone-only", async ({
  page,
}) => {
  const { lender, middle, blocker } = await seedInheritedRank();
  await page.setViewportSize({ width: 390, height: 844 });
  await enableIssuesAcross(page);
  await page.goto("/issues");

  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", lender.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", middle.key);
  const blockerRow = rows.nth(2);
  await expect(blockerRow).toHaveAttribute("data-issue-row", blocker.key);
  const title = blockerRow.getByRole("cell").filter({ hasText: "Prepare inputs" });
  const mark = title.getByText(/^Ranked by/);
  await expect(mark).toBeVisible();
  const rankSource = mark.getByRole("link", { name: lender.key, exact: true });
  await expect(rankSource).toBeVisible();
  await expect(rankSource).toHaveAttribute("href", `/issues/${lender.key}`);

  await expect
    .poll(() =>
      mark.evaluate((element) => {
        const viewport = document.documentElement;
        const scroller = element.closest('[data-testid="issues-across-scroll"]');
        if (!(scroller instanceof HTMLElement))
          throw new Error("The issue table has no scroll box");
        const box = scroller.getBoundingClientRect();
        const mark = element.getBoundingClientRect();
        return {
          width: viewport.clientWidth,
          pageScrollWidth: viewport.scrollWidth,
          tableScrollLeft: scroller.scrollLeft,
          markFits: element.scrollWidth <= element.clientWidth,
          markInView:
            mark.left >= Math.max(0, box.left) &&
            mark.right <= Math.min(viewport.clientWidth, box.right) &&
            mark.top >= Math.max(0, box.top) &&
            mark.bottom <= Math.min(viewport.clientHeight, box.bottom),
        };
      })
    )
    .toEqual({
      width: 390,
      pageScrollWidth: 390,
      tableScrollLeft: 0,
      markFits: true,
      markInView: true,
    });
});
