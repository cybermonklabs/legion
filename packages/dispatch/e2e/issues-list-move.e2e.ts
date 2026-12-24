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
});
