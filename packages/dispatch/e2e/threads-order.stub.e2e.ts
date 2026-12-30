/** @stack stub
 *  One thread order everywhere, in the surface the Inbox draws itself over one fixed
 *  answer: an ask's own thread in the reading pane, with the fold and the reply box the chosen
 *  order places.
 *
 *  The fixture supplies the regular ask and six replies. The test exercises the reader's own
 *  order stored in the browser. The document block, margin and anchored comment threads in
 *  `threads-order.e2e.ts` use the live document and its room.
 */
import { expect } from "@playwright/test";

import { inboxPane } from "./inbox-pane";
import { holdReadMarks, replyRowId, sessionActor, THREAD_SESSION } from "./inbox-threads";
import { shellEndpoints } from "./stub/fixtures/endpoints/shell";
import { threadEndpoints } from "./stub/fixtures/endpoints/threads";
import { fixtured } from "./stub/fixtures/fixtured";
import { agentSession, askThread, person, project } from "./stub/fixtures/world";
import { FOLD_ORDERS, foldParts, REPLIES, setThreadOrder, verticalOrder } from "./threads-order";

const ASK_ID = "019a2c01-0000-7000-8000-000000000001";
const REPLY_ROWS = REPLIES.map((body, index) => ({
  body,
  id: `019a2c01-0000-7000-8000-0000000001${index + 10}`,
}));

function readThrough(through: number) {
  const signedInAs = person("alice");
  return {
    agentSessions: [agentSession(THREAD_SESSION)],
    projects: [project({ key: "CORE", name: "Core" })],
    signedInAs,
    threads: [
      askThread({
        answer: { by: signedInAs.login, selected: ["Ship"] },
        at: "2026-01-01T00:00:00.000Z",
        author: sessionActor(),
        id: ASK_ID,
        issue: { key: "CORE-2", project: "CORE", title: "Lease handover" },
        options: ["Ship", "Hold"],
        question: "Ship the lease handover?",
        readThrough: through,
        replies: REPLY_ROWS,
      }),
    ],
  };
}

const endpoints = [...shellEndpoints, ...threadEndpoints];
const askTest = fixtured(endpoints, () => readThrough(4));
const unreadAskTest = fixtured(endpoints, () => readThrough(2));

askTest("an ask's thread folds and places its box by the chosen order", async ({ page }) => {
  await holdReadMarks(page);
  for (const [order, expected] of FOLD_ORDERS) {
    await page.goto("/");
    await setThreadOrder(page, order);
    const row = page.locator(`[data-inbox-row="${replyRowId(ASK_ID)}"]`);
    await expect(row).toBeVisible();
    await row.locator("time").first().click();
    const thread = inboxPane(page).getByTestId(`thread-${ASK_ID}`);
    await expect(thread, order).toBeVisible();
    expect(await verticalOrder(foldParts(thread, 4)), order).toEqual(expected);
  }
});

unreadAskTest(
  "an ask's thread leaves every unread reply on screen and folds only the read ones",
  async ({ page }) => {
    await holdReadMarks(page);
    await page.goto("/");
    await setThreadOrder(page, "oldest");
    const row = page.locator(`[data-inbox-row="${replyRowId(ASK_ID)}"]`);
    await expect(row).toBeVisible();
    await row.locator("time").first().click();
    const thread = inboxPane(page).getByTestId(`thread-${ASK_ID}`);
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
