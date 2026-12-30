/** @stack real
 * Dispatch serves an issue whose decisions wait for review, and a real browser opens a Change on
 * one in the new issue page's Decisions view: Ctrl+Enter in its Your change box sends the change,
 * as its Send change button does, the key every Dispatch text box sends on
 * (`web/src/hooks/submitOnModifiedEnter.ts`). */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { listComments } from "./api";
import { seedReviewList } from "./issue-layout-seed";
import { phase } from "./issue-page";
import { DESKTOP, nodeRow } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { decisionsPartRows } from "./issue-page-q";
import { expect, test } from "./test";

// SLOW(>=2s): Seeds an issue whose decisions wait for review, opens a Change on one and sends it by its key, then waits for the server's comment and the redrawn list.
test("Ctrl+Enter in a decision's Your change box sends the change, as Send change does", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    const changed = blockNodeId(seeded.specSlug, seeded.tiedNewer);
    const words = "Tie it to the first statement instead.";
    await page.setViewportSize(DESKTOP);
    await openPreset(page, seeded.key, "decisions");
    await expect
      .poll(() => decisionsPartRows(page, "review"), {
        message: "the decision waits for review before the Change",
      })
      .toContain(changed);
    const row = nodeRow(page, changed).first();
    await row.locator('button[data-row-action="change"]').click();
    const field = row.getByLabel(CONTROL_LABELS.your_change);
    await field.fill(words);
    await field.press("ControlOrMeta+Enter");
    await expect
      .poll(async () => (await listComments(seeded.key)).some((one) => one.body === words), {
        message: "Ctrl+Enter in the Your change box sent the change",
      })
      .toBe(true);
    await expect
      .poll(() => decisionsPartRows(page, "review"), {
        message: "the changed decision left the review list",
      })
      .not.toContain(changed);
  });
});
