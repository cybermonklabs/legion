/** @stack stub
 *  One thread order everywhere, in the surface the Inbox draws itself over one fixed
 *  answer: an ask's own thread in the reading pane, with the fold the chosen order places and
 *  the reply box the card holds in its foot in either order.
 *
 *  The fixture puts another ask above the one the test opens. The test exercises the reader's
 *  order stored in the browser. The document block, margin and anchored comment threads in
 *  `threads-order.e2e.ts` use the live document and its room.
 */
import { expect, type Page } from "@playwright/test";

import type { Body, Result } from "../web/src/api/paths";
import { answers, type Endpoint, UnmodelledRequest } from "./fake/endpoint";
import { issueEndpoints } from "./fake/endpoints/issues";
import { shellEndpoints } from "./fake/endpoints/shell";
import { threadEndpoints } from "./fake/endpoints/threads";
import { replacing } from "./fake/hidden";
import { agentSession, askThread, person, project } from "./fake/world";
import { inboxList, inboxPane, openFootConversation, selectedRow } from "./inbox-pane";
import { holdReadMarks, replyRowId, sessionActor, THREAD_SESSION } from "./inbox-threads";
import { MARKS, writesMark } from "./mark-requests";
import { fixtured } from "./stub/fixtures/fixtured";
import { FOLD_ORDERS, foldParts, REPLIES, setThreadOrder, verticalOrder } from "./threads-order";

const ASK_ID = "019a2c01-0000-7000-8000-000000000001";
const FIRST_ASK_ID = "019a2c01-0000-7000-8000-000000000002";
const LAST_REPLY_AT = "2026-01-01T00:00:06.000Z";
const FIRST_ASK_LAST_REPLY_AT = "2026-01-01T00:00:08.000Z";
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
        answer: { by: signedInAs.login, selected: ["Wait"] },
        at: "2026-01-01T00:00:07.000Z",
        author: sessionActor(),
        id: FIRST_ASK_ID,
        issue: { key: "CORE-3", project: "CORE", title: "Mirror restart" },
        options: ["Wait", "Restart"],
        question: "Wait for the mirror restart?",
        readThrough: 0,
        replies: [
          { body: "The mirror is still syncing.", id: "019a2c01-0000-7000-8000-000000000202" },
        ],
      }),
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

function readMark(id: string, through: string) {
  const body = {
    items: [{ id, kind: "thread", read_through: through }],
  } satisfies Body<"/api/v2/me/marks", "patch">;
  return JSON.stringify(body);
}

const ASK_READ = readMark(ASK_ID, LAST_REPLY_AT);

const readMarks: Endpoint = {
  answer: (_world, request) => {
    const sent = request.body?.toString("utf8");
    if (sent !== ASK_READ && sent !== readMark(FIRST_ASK_ID, FIRST_ASK_LAST_REPLY_AT)) {
      throw new UnmodelledRequest("expected read_through for the newest reply");
    }
    return answers({ updated: 1 } satisfies Result<"/api/v2/me/marks", "patch">);
  },
  method: "PATCH",
  path: MARKS,
};

interface ReadMarkObservation {
  readonly body: string | null;
  readonly status: number;
}

function observeReadMarks(page: Page) {
  const marks: ReadMarkObservation[] = [];
  page.on("response", (response) => {
    const request = response.request();
    if (writesMark("thread", ASK_ID)(request)) {
      marks.push({ body: request.postData(), status: response.status() });
    }
  });
  return marks;
}

async function expectReadMark(marks: readonly ReadMarkObservation[], status: number) {
  await expect
    .poll(() => marks, { message: "observe the intended thread read mark" })
    .toContainEqual({ body: ASK_READ, status });
}

async function openTarget(page: Page) {
  const rows = inboxList(page).locator("[data-inbox-row]");
  const first = replyRowId(FIRST_ASK_ID);
  const target = replyRowId(ASK_ID);
  const pane = inboxPane(page);
  const firstThread = pane.getByTestId(`thread-${FIRST_ASK_ID}`);
  const targetThread = pane.getByTestId(`thread-${ASK_ID}`);
  await expect(rows).toHaveCount(2);
  await expect(rows.first()).toHaveAttribute("data-inbox-row", first);
  await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", target);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", first);
  await expect(firstThread).toBeVisible();
  await expect(targetThread).toHaveCount(0);
  await rows.nth(1).locator("time").first().click();
  await expect(selectedRow(page), "select the intended lease handover row").toHaveAttribute(
    "data-inbox-row",
    target
  );
  await expect(firstThread).toHaveCount(0);
  await expect(targetThread).toBeVisible();
  await openFootConversation(pane.locator("[data-held-foot]"));
  return targetThread;
}

const endpoints = [...shellEndpoints, ...threadEndpoints, ...issueEndpoints];
const askTest = fixtured(replacing(endpoints, readMarks), () => readThrough(4));
const unreadAskTest = fixtured(endpoints, () => readThrough(2));

askTest("an ask's thread folds and places its box by the chosen order", async ({ page }) => {
  const marks = observeReadMarks(page);
  for (const [order, expected] of FOLD_ORDERS) {
    await page.goto("/");
    await setThreadOrder(page, order);
    const thread = await openTarget(page);
    const { box: threadBox, ...threadParts } = foldParts(thread, 4);
    expect(await verticalOrder(threadParts), order).toEqual(
      expected.filter((part) => part !== "box")
    );
    await expect(threadBox, `${order}: a Reply box in the thread`).toHaveCount(0);
    const box = inboxPane(page)
      .locator("article[data-ask-card]")
      .filter({ has: page.getByTestId(`thread-${ASK_ID}`) })
      .getByRole("textbox", { name: "Reply" });
    await expect(box, `${order}: the card's Reply boxes`).toHaveCount(1);
    await expect(box, order).toBeVisible();
    expect(
      await box.evaluate((held) => held.closest("[data-held-foot]") !== null),
      `${order}: its box stands in the foot held at the column's bottom`
    ).toBe(true);
  }
  await expectReadMark(marks, 200);
});

unreadAskTest(
  "an ask's thread leaves every unread reply on screen and folds only the read ones",
  async ({ page }) => {
    const marks = observeReadMarks(page);
    await holdReadMarks(page);
    await page.goto("/");
    await setThreadOrder(page, "oldest");
    const thread = await openTarget(page);
    await expect(thread.getByRole("button", { name: "Show 2 earlier replies" })).toBeVisible();
    for (const place of [3, 4, 5, 6]) {
      await expect(thread.getByText(REPLIES[place - 1] ?? ""), `reply ${place}`).toBeVisible();
    }
    for (const place of [1, 2]) {
      await expect(thread.getByText(REPLIES[place - 1] ?? "")).toHaveCount(0);
    }
    await thread.getByText(REPLIES.at(-1) ?? "").scrollIntoViewIfNeeded();
    await expectReadMark(marks, 503);
  }
);
