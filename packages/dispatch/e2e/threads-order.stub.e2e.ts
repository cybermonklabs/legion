/** @stack stub
 *  One thread order everywhere, in the surface the Inbox draws itself over one fixed
 *  answer: an ask's own thread in the reading pane, with the fold and the reply box the chosen
 *  order places.
 *
 *  Every row reads what the page draws over one fixed answer, the order being the reader's own
 *  choice kept in their browser, so each states the ask and its six replies it reads, answered by
 *  the fixtures' endpoints (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The rows
 *  that read a document block's thread, a margin thread and the comment thread in the reading
 *  pane are in `threads-order.e2e.ts`: all three sit on the live document, since the comment
 *  thread is anchored to the spec and the pane draws it inside the spec's live room (the
 *  in-document pane, R3).
 */
import { expect } from "@playwright/test";

import { inboxPane } from "./inbox-pane";
import { holdReadMarks, replyRowId, sessionActor, THREAD_SESSION } from "./inbox-threads";
import { shellEndpoints } from "./stub/fixtures/endpoints/shell";
import { threadEndpoints } from "./stub/fixtures/endpoints/threads";
import { fixtured } from "./stub/fixtures/fixtured";
import { agentSession, askThread, issue, project } from "./stub/fixtures/world";
import { FOLD_ORDERS, foldParts, REPLIES, setThreadOrder, verticalOrder } from "./threads-order";

const ASK_ID = "019a2c01-0000-7000-8000-000000000001";
const REPLY_IDS = REPLIES.map((_, at) => `019a2c01-0000-7000-8000-0000000001${at + 10}`);

function readThrough(through: number) {
  return {
    agentSessions: [agentSession(THREAD_SESSION)],
    projects: [project({ key: "CORE", name: "Core" })],
    threads: [
      askThread({
        answer: { by: "alice", selected: ["Ship"] },
        at: "2026-01-01T00:00:00.000Z",
        author: sessionActor(),
        id: ASK_ID,
        issue: { ...issue({ key: "CORE-2", title: "Lease handover" }), project: "CORE" },
        options: ["Ship", "Hold"],
        question: "Ship the lease handover?",
        readThrough: through,
        replies: REPLIES,
        replyIds: REPLY_IDS,
      }),
    ],
  };
}

const pages = [...shellEndpoints, ...threadEndpoints];
const askTest = fixtured(pages, readThrough(4));
const unreadAskTest = fixtured(pages, readThrough(2));

askTest("an ask's thread folds and places its box by the chosen order", async ({ page }) => {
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
