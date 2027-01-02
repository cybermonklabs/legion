/** @stack real the Conversation Tree writes and reloads Dates in placed posts */
import { createComment, createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { dateDialog, openDateMention } from "./writing-boxes";

// SLOW(>=2s): a real Conversation Tree opens two Date dialogs and saves both writes.
test("the Conversation Tree holds a draft while Date is open and saves dates from both row editors", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Conversation dates" });
  const post = await createComment(issue.key, {
    body: "- The existing post.",
    under: `dispatch://${issue.key}`,
  });
  await page.clock.install();
  const saves: unknown[] = [];
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v2/issues/${issue.key}/comments`
    ) {
      saves.push(request.postDataJSON());
    }
  });
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);

  const row = page.locator(`[data-tree-row="comment/${post.id}"]`);
  await row.click();
  await row.press("Enter");
  const draft = page.locator("[data-tree-line]").getByRole("textbox", { name: "Row words" });
  await openDateMention(draft);
  await draft.press("Enter");
  const draftDialog = dateDialog(draft);
  const draftDay = draftDialog.getByLabel("Date", { exact: true });
  await expect(draftDay).toBeFocused();
  await page.clock.fastForward(121_000);
  await expect(draftDay).toBeFocused();
  await expect(draft).toHaveValue("@date");
  expect(saves).toEqual([]);
  await draftDay.fill("2026-10-06");
  await draftDialog.getByRole("button", { name: "Insert date" }).click();
  await expect(draft).toBeFocused();
  await expect(draft).toHaveValue(/dispatch-time:2026-10-06/u);
  await draft.press("Escape");
  await expect
    .poll(() => saves)
    .toEqual([
      expect.objectContaining({ body: expect.stringContaining("dispatch-time:2026-10-06") }),
    ]);
  const savedDraft = page.locator("span[data-dispatch-time]").filter({ hasText: /^2026-10-06$/u });
  await expect(savedDraft).toBeVisible();

  await row.click();
  await row.press("e");
  const editor = row.getByRole("textbox", { name: "Row words" });
  await expect(editor).toBeFocused();
  await editor.press("End");
  await editor.press("Space");
  await openDateMention(editor);
  await editor.press("Enter");
  const editDialog = dateDialog(editor);
  const editDay = editDialog.getByLabel("Date", { exact: true });
  await expect(editDay).toBeFocused();
  await editDay.fill("2026-10-07");
  await editDialog.getByRole("button", { name: "Insert date" }).click();
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue(/dispatch-time:2026-10-07/u);
  await editor.press("Enter");
  const savedEdit = row.locator("span[data-dispatch-time]").filter({ hasText: /^2026-10-07$/u });
  await expect(savedEdit).toBeVisible();

  await page.reload();
  await expect(savedDraft).toBeVisible();
  await expect(savedEdit).toBeVisible();
});
