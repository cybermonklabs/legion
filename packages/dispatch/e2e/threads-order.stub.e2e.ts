/** @stack stub
 *  One thread order everywhere, in the surface the Inbox draws itself over one fixed
 *  answer: an ask's own thread in the reading pane, with the fold the chosen order places and
 *  the reply box the card holds in its foot in either order.
 *
 *  Every row reads what the page draws over one fixed answer, the order being the reader's own
 *  choice kept in their browser, so each runs against a recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The rows that read a document
 *  block's thread, a margin thread and the comment thread in the reading pane are in
 *  `threads-order.e2e.ts`: all three sit on the live document, since the comment thread is
 *  anchored to the spec and the pane draws it inside the spec's live room (the in-document pane,
 *  R3).
 */
import { expect } from "@playwright/test";

import { inboxPane } from "./inbox-pane";
import { holdReadMarks, replyRowId } from "./inbox-threads";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";
import {
  FOLD_ORDERS,
  foldParts,
  REPLIES,
  readAskThrough,
  seedThreads,
  setThreadOrder,
  verticalOrder,
} from "./threads-order";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //stub/api/v1/artifacts/901bafa6-b3e7-46c5-baf0-c962559a6be9",
    row: "an ask's thread leaves every unread reply on screen and folds only the read ones",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/artifacts/901bafa6-b3e7-46c5-baf0-c962559a6be9/text",
    row: "an ask's thread leaves every unread reply on screen and folds only the read ones",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/artifacts/901bafa6-b3e7-46c5-baf0-c962559a6be9/text?blocks=true",
    row: "an ask's thread leaves every unread reply on screen and folds only the read ones",
  }
);

const askTest = stubbed(async () => {
  const seeded = await seedThreads();
  await readAskThrough(seeded.askIssue, seeded.askId, 4);
  return seeded;
});

const unreadAskTest = stubbed(async () => {
  const seeded = await seedThreads();
  await readAskThrough(seeded.askIssue, seeded.askId, 2);
  return seeded;
});

unreadAskTest.use({ abortsUnanswered });

askTest("an ask's thread folds and places its box by the chosen order", async ({ page, scene }) => {
  for (const [order, expected] of FOLD_ORDERS) {
    await page.goto("/");
    await setThreadOrder(page, order);
    const row = page.locator(`[data-inbox-row="${replyRowId(scene.askId)}"]`);
    await expect(row).toBeVisible();
    await row.locator("time").first().click();
    const thread = inboxPane(page).getByTestId(`thread-${scene.askId}`);
    await expect(thread, order).toBeVisible();
    // The card holds the reply box in its foot, held at the column's bottom in both orders
    // (as `inbox-thread-order.e2e.ts` reads it): the thread orders its fold and its replies by
    // the chosen order, holds no box of its own, and the card's one Reply box stands in
    // `[data-held-foot]`.
    const { box: threadBox, ...threadParts } = foldParts(thread, 4);
    expect(await verticalOrder(threadParts), order).toEqual(
      expected.filter((part) => part !== "box")
    );
    await expect(threadBox, `${order}: a Reply box in the thread`).toHaveCount(0);
    const box = inboxPane(page)
      .locator("article[data-ask-card]")
      .filter({ has: page.getByTestId(`thread-${scene.askId}`) })
      .getByRole("textbox", { name: "Reply" });
    await expect(box, `${order}: the card's Reply boxes`).toHaveCount(1);
    await expect(box, order).toBeVisible();
    expect(
      await box.evaluate((held) => held.closest("[data-held-foot]") !== null),
      `${order}: its box stands in the foot held at the column's bottom`
    ).toBe(true);
  }
});

unreadAskTest(
  "an ask's thread leaves every unread reply on screen and folds only the read ones",
  async ({ page, scene }) => {
    await holdReadMarks(page);
    await page.goto("/");
    await setThreadOrder(page, "oldest");
    const row = page.locator(`[data-inbox-row="${replyRowId(scene.askId)}"]`);
    await expect(row).toBeVisible();
    await row.locator("time").first().click();
    const thread = inboxPane(page).getByTestId(`thread-${scene.askId}`);
    await expect(thread).toBeVisible();
    await expect(thread.getByRole("button", { name: "Show 2 earlier replies" })).toBeVisible();
    for (const place of [3, 4, 5, 6]) {
      await expect(thread.getByText(REPLIES[place - 1] ?? ""), `reply ${place}`).toBeVisible();
    }
    for (const place of [1, 2]) {
      await expect(thread.getByText(REPLIES[place - 1] ?? ""), `reply ${place}`).toHaveCount(0);
    }
  }
);
