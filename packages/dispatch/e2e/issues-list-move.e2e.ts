/** @stack real Rank moves are written to Dispatch and read after reloading. */
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";

test("Shift+J moves an issue between two issues of another project and the order survives reload", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const moving = await createIssue({ project: "AA", title: "Move this issue" });
  const left = await createIssue({ project: "BB", title: "Earlier Beta issue" });
  const right = await createIssue({ project: "BB", title: "Later Beta issue" });
  await page.goto("/issues");
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator('[data-list-part="issue-row"]');
  await expect(rows.nth(0)).toHaveAccessibleName(`${moving.key} Move this issue`);
  await expect(rows.nth(1)).toHaveAccessibleName(`${left.key} Earlier Beta issue`);
  await expect(rows.nth(2)).toHaveAccessibleName(`${right.key} Later Beta issue`);

  await rows.nth(0).focus();
  await page.keyboard.press("Shift+J");
  await expect(rows.nth(0)).toHaveAccessibleName(`${left.key} Earlier Beta issue`);
  await expect(rows.nth(1)).toHaveAccessibleName(`${moving.key} Move this issue`);
  await expect(rows.nth(1)).toBeFocused();

  await expect
    .poll(async () => {
      const response = await page.request.get("/api/v2/issues?sort=rank&open=true");
      expect(response.status()).toBe(200);
      const answer = await response.json();
      return answer.items.map((issue: { key: string }) => issue.key);
    })
    .toEqual([left.key, moving.key, right.key]);
  await page.reload();
  await expect(rows.nth(1)).toHaveAccessibleName(`${moving.key} Move this issue`);

  const movingBox = await rows.nth(1).boundingBox();
  const targetBox = await rows.nth(2).boundingBox();
  if (movingBox === null || targetBox === null) throw new Error("The drag rows are not visible.");
  const x = movingBox.x + movingBox.width / 2;
  const y = movingBox.y + movingBox.height / 2;
  const drop = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === `/api/v1/issues/${moving.key}`
  );
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x, y + 10);
  await page.mouse.move(x, targetBox.y + targetBox.height / 2, { steps: 15 });
  await page.mouse.up();
  expect((await drop).status()).toBe(200);
  await expect(rows.nth(2)).toHaveAccessibleName(`${moving.key} Move this issue`);

  const rejected = Promise.withResolvers<void>();
  await page.route(`**/api/v1/issues/${moving.key}`, async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    await rejected.promise;
    await route.fulfill({ status: 409, json: { code: "ISSUE_CHANGED", message: "Issue changed" } });
  });
  await rows.nth(2).focus();
  await page.keyboard.press("Shift+K");
  try {
    await expect(rows.nth(1)).toHaveAccessibleName(`${moving.key} Move this issue`);
  } finally {
    rejected.resolve();
  }
  await expect(table.locator("[data-issue-row]").last()).toHaveAccessibleName(
    `${moving.key} Move this issue`
  );
  await expect(page.getByRole("alert").filter({ hasText: "The list changed" })).toBeVisible();
});
