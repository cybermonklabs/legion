/** @stack real
 *  The row seeds a top-level issue and two comments through the API and reads
 *  `/issues/<key>/conversation` with the new issue page on: the server decides the conversation
 *  tree drawn from its answer, on whose comment row the row opens the command palette. */

import { createComment, createIssue, createProject } from "./api";
import { gotoIssue, phase } from "./issue-page";
import { expectViewTookFocus } from "./issue-page-g";
import { expect, test } from "./test";

interface TreeSeed {
  readonly comment: string;
  readonly key: string;
}

async function seedTwoComments(): Promise<TreeSeed> {
  await createProject({ key: "TREE", name: "Ordered log" });
  const issue = await createIssue({ project: "TREE", title: "Keep the log in order" });
  const first = await createComment(issue.key, { body: "Writes keep their order." });
  await createComment(issue.key, { body: "A reader never sees a later write first." });
  return { comment: first.id, key: issue.key };
}

// SLOW(>=2s): it seeds an issue with two comments, loads the page and drives the palette.
test("a dialog opened from a row of the tree gives the focus back to the row", async ({
  browser,
}) => {
  await phase(browser, seedTwoComments, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectViewTookFocus(page);
    const row = page.locator(`[data-conversation-tree] [data-tree-row="comment/${seeded.comment}"]`);
    await expect(row, "the tree draws no row of the seeded comment").toBeVisible();
    await row.focus();
    await expect(row).toBeFocused();
    await page.keyboard.press("ControlOrMeta+k");
    await expect(page.getByRole("dialog"), "Ctrl+K opens no dialog").toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog"), "Escape leaves the dialog open").toHaveCount(0);
    await expect(row, "the dialog's close left the focus off the row that opened it").toBeFocused();
  });
});
