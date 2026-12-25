/** @stack real Rank moves are written to Dispatch and read after reloading. */
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";

// SLOW(>=2s): seeds two projects and three issues, enables the preview, and reloads the list.
test("moves an issue between projects by keyboard and drag, and rolls back a refused move", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const moving = await createIssue({ project: "AA", title: "Move this issue" });
  const above = await createIssue({ project: "BB", title: "Earlier Beta issue" });
  const below = await createIssue({ project: "BB", title: "Later Beta issue" });

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
  const rejected = Promise.withResolvers<void>();
  let refuseMove = false;
  await page.route(`**/api/v1/issues/${moving.key}`, async (route) => {
    if (!refuseMove || route.request().method() !== "PATCH") return route.fallback();
    await rejected.promise;
    await route.fulfill({ status: 409, json: { code: "ISSUE_CHANGED", error: "Issue changed" } });
  });
  await page.goto("/issues");
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", above.key);
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", below.key);

  await rows.nth(0).focus();
  await page.keyboard.press("Shift+J");
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", above.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(1)).toBeFocused();

  await expect
    .poll(async () => {
      const response = await page.request.get(
        "/api/v2/issues?sort=rank&open=true&limit=100&offset=0"
      );
      expect(response.status()).toBe(200);
      const answer = await response.json();
      return answer.items.map((issue: { key: string }) => issue.key);
    })
    .toEqual([above.key, moving.key, below.key]);
  await page.reload();
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", below.key);

  const from = await rows.nth(1).getByRole("cell", { name: "AA", exact: true }).boundingBox();
  const to = await rows.nth(2).boundingBox();
  if (from === null || to === null) throw new Error("The drag rows are not visible.");
  const x = from.x + from.width / 2;
  const y = from.y + from.height / 2;
  const drop = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === `/api/v1/issues/${moving.key}`
  );
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x, y + 10);
  await page.mouse.move(x, to.y + to.height / 2, { steps: 15 });
  await page.mouse.up();
  expect((await drop).status()).toBe(200);
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", moving.key);

  refuseMove = true;
  try {
    await rows.nth(2).focus();
    await page.keyboard.press("Shift+K");
    await expect(rows.nth(1)).toHaveAttribute("data-issue-row", moving.key);
    await expect(rows.nth(1)).toBeFocused();
  } finally {
    rejected.resolve();
  }
  await expect(page.getByRole("alert")).toHaveText(
    "The list changed while you were moving this issue. Try again."
  );
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(2)).toBeFocused();
});
