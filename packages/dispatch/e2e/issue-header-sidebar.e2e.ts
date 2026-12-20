/** @stack real a refused write's words read from a server's own refusal
 *  INFRA-6758 t-header-sidebar's rows on the real stack (plan PR 5; Verification c-quality): the
 *  head's two refusals say the page's word list's sentences, not words of their own. */
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";

/** One root issue of a project of its own, which the new page's header draws. */
async function seedRootIssue(): Promise<string> {
  await createProject({ key: "HSW", name: "Header words" });
  return (await createIssue({ project: "HSW", title: "The issue whose writes are refused" })).key;
}

// Verification c-quality's two word-list rows: each refusal the head says is its entry of the
// page's word list (`STATE_LINES`), so a word list that changes the sentence changes what the
// head says. Their control sets each entry to a test value in the build and restores the
// hard-coded sentence of `issue-page/IssueHeader.tsx` at 6cc7414f; the row fails there.
test("the header failure to pin draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.route(`**/api/v1/me/issues/${key}/state`, (route) =>
    route.request().method() === "PUT"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await page.goto(`/issues/${key}?issue_page=new`);
  await page.getByRole("button", { name: CONTROL_LABELS.issue_actions }).first().click();
  await page.locator('button[data-issue-action="pin"]').first().click();
  await expect(page.getByText(STATE_LINES.header_pin_failed, { exact: true })).toBeVisible();
});

test("the header failure to update the issue draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.route(`**/api/v1/issues/${key}`, (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await page.goto(`/issues/${key}?issue_page=new`);
  // A title's write, which the header says refused in its own line; a status pick alone rolls
  // back in its control instead.
  await page.getByRole("button", { name: CONTROL_LABELS.edit_title }).first().click();
  const title = page.getByRole("textbox", { name: "Issue title" });
  await title.fill("A title the server refuses");
  await title.press("Enter");
  await expect(page.getByText(STATE_LINES.header_update_failed, { exact: true })).toBeVisible();
});
