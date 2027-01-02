/** @stack real the issue and the comment in its conversation's tree are written through the API */

import { createIssue, createProject } from "./api";
import { gotoIssue, phase, viewportAt } from "./issue-page";
import { expect, type Locator, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { comment } from "./tree-arrivals";
import { assertPageFits } from "./unclipped";

function treeWords(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"] [data-tree-words]`);
}

// SLOW(>=2s): an issue and a comment written, a sign-in, and one load of the issue's tree waited out
test("a tree row's reference whose target is gone wraps inside the page at 390 px", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "A chip whose target is gone" });
      const block = "4f4f7706-5e2f-4f98-ba08-ba9afa843985";
      const address = `dispatch://${issue.key}/artifact/release-notes-md#b-${block}`;
      const id = await comment(
        issue.key,
        `dispatch://${issue.key}`,
        `Bob reads ${address} before the release.`,
        false
      );
      return { address, comment: id, key: issue.key };
    },
    async (page, seeded) => {
      await page.setViewportSize(viewportAt(390));
      const words = treeWords(page, seeded.comment);
      const settling = await watchLoad(page);
      await expectNothingLater(page, settling, async () => {
        await gotoIssue(page, `/issues/${seeded.key}/conversation?conversation=tree`);
        await expect(words, "the comment draws no row in the tree").toHaveCount(1);
      });
      const chip = words.locator("a[data-dispatch-missing]");
      await expect(chip, "the comment's row draws no reference to a gone target").toHaveCount(1);
      await expect(chip, "the reference does not draw its target's whole address").toHaveText(
        seeded.address
      );
      await assertPageFits(page);
    }
  );
});
