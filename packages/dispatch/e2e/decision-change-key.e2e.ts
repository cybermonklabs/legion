/** @stack real
 * Dispatch serves an issue whose decisions wait for review, and a real browser opens a Change on
 * one in the issue page: Ctrl+Enter in its Your change box sends the change, as its Send change
 * button does, the key every Dispatch text box sends on (`web/src/hooks/submitOnModifiedEnter.ts`). */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { listComments } from "./api";
import { afterPress } from "./held-press";
import { seedReviewList } from "./issue-layout-seed";
import { phase } from "./issue-page";
import { expect, type Locator, type Page, test } from "./test";

async function decisionCard(page: Page, key: string, view: string): Promise<Locator> {
  await page.goto(`/issues/${key}/${view}`);
  const card = page
    .locator("[data-decision-card]:visible")
    .filter({ hasText: "Tie the second statement" });
  await expect(card, `${view} draws the decision once`).toHaveCount(1);
  return card;
}

// SLOW(>=2s): Seeds an issue whose decisions wait for review, opens a Change on one and sends it by its key, then waits for the server's comment.
test("Ctrl+Enter in a decision's Your change box sends the change, as Send change does", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  await phase(browser, seedReviewList, async (page, seeded) => {
    const words = "Tie it to the first statement instead.";
    const card = await decisionCard(page, seeded.key, "decisions");
    await card.getByRole("button", { exact: true, name: "Change" }).click();
    const field = card.getByLabel(CONTROL_LABELS.your_change);
    await field.fill(words);
    await field.press("ControlOrMeta+Enter");
    await expect
      .poll(async () => (await listComments(seeded.key)).some((one) => one.body === words), {
        message: "Ctrl+Enter in the Your change box sent the change",
      })
      .toBe(true);
    await expect(field, "the sent change closes its box").toHaveCount(0);
  });
});

// SLOW(>=2s): an issue whose decisions wait for review seeded, then a load of each view that draws the Change.
test("Cancel in a decision's Your change box pressed by key gives the focus back to Change", async ({
  browser,
}) => {
  await phase(browser, seedReviewList, async (page, seeded) => {
    for (const view of ["decisions", "dashboard"] as const) {
      const card = await decisionCard(page, seeded.key, view);
      const change = card.getByRole("button", { exact: true, name: "Change" });
      await change.press("Enter");
      const field = card.getByLabel(CONTROL_LABELS.your_change);
      await expect(field, `${view}: Change opens its box`).toBeVisible();
      await page.keyboard.press("Tab");
      await expect(field, `${view}: Tab from Change reaches its box`).toBeFocused();
      await card.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel }).press("Enter");
      await expect(field, `${view}: Cancel closes the box`).toHaveCount(0);
      await afterPress(page);
      await expect(change, `${view}: Change has the focus again`).toBeFocused();
    }
  });
});
