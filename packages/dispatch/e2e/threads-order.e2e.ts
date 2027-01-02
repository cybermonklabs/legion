/** @stack real two live documents, each with its own room; the margin sits on the live document;
 *  the reading pane draws the anchored comment thread inside its document's live room, which the
 *  stub layer does not serve */
import { INBOX_THREAD_KINDS } from "@legion/contracts";
import { openAgents } from "./agents";
import { listMyReplies } from "./api";
import { drawer } from "./inbox-drawer";
import { inboxPane, openFootConversation, selectRow } from "./inbox-pane";
import { holdReadMarks, replyRowId } from "./inbox-threads";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { expect, type Locator, type Page, test } from "./test";
import {
  collapsedParts,
  DECISION_BLOCK,
  expand,
  FOLD_ORDERS,
  foldParts,
  openInPane,
  REPLIES,
  ROOT,
  readAskThrough,
  readThrough,
  seedThreads,
  setThreadOrder,
  verticalOrder,
} from "./threads-order";
import { asUser } from "./users";

test("a document block's thread folds and places its box by the chosen order", async ({
  browser,
}) => {
  test.slow();
  const seeded = await seedThreads();
  await readAskThrough(seeded.blockIssue, seeded.blockAsk, 4);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [order, expected] of FOLD_ORDERS) {
      await page.goto("/");
      await setThreadOrder(page, order);
      await page.goto(`/issues/${seeded.blockIssue}/spec`);
      const block = page.locator(`[data-dispatch-ask-block="${DECISION_BLOCK}"]`);
      const parts = foldParts(block, 4);
      await expect(block.getByTestId(`thread-${seeded.blockAsk}`), order).toBeVisible();
      await expect(parts.fold, order).toBeVisible();
      const writeReply = block.getByRole("button", { name: "Write a reply" });
      await expect(writeReply, order).toBeVisible();
      await writeReply.click();
      await expect(parts.box, order).toBeVisible();
      expect(await verticalOrder(parts), order).toEqual(expected);
    }
  } finally {
    await alice.close();
  }
});

test("a margin thread and the Conversation show every reply in the chosen order", async ({
  browser,
}) => {
  test.slow();
  const seeded = await seedThreads();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await setThreadOrder(page, "oldest");

    await page.goto(`/issues/${seeded.commentIssue}/conversation`);
    const card = page.locator(`[data-turn="comment:${seeded.comment}"]`);
    await expect(card).toBeVisible();
    await expand(card);
    const replies = card.getByRole("list", { name: "Replies" }).getByRole("listitem");
    await expect(replies).toHaveCount(6);
    expect(await replies.allTextContents()).toEqual(
      REPLIES.map((reply) => expect.stringContaining(reply))
    );

    await page.goto(`/issues/${seeded.commentIssue}/spec?comment=${seeded.comment}`);
    const margin = page.locator(`[data-margin-item="${seeded.comment}"]`);
    await expect(margin).toBeVisible();
    await expand(margin);
    const marginReplies = margin.getByRole("list", { name: "Replies" }).getByRole("listitem");
    await expect(marginReplies).toHaveCount(6);
    expect(await marginReplies.allTextContents()).toEqual(
      REPLIES.map((reply) => expect.stringContaining(reply))
    );
    const marginBox = margin.getByRole("textbox", { name: "Reply" });
    expect(
      await verticalOrder({
        box: marginBox,
        last: marginReplies.last(),
        root: margin.getByText(ROOT).first(),
      })
    ).toEqual(["root", "last", "box"]);

    await setThreadOrder(page, "newest");
    await page.goto(`/issues/${seeded.commentIssue}/conversation`);
    await expand(card);
    await expect(replies).toHaveCount(6);
    expect(await replies.allTextContents()).toEqual(
      [...REPLIES].reverse().map((reply) => expect.stringContaining(reply))
    );

    await page.goto(`/issues/${seeded.commentIssue}/spec?comment=${seeded.comment}`);
    await expect(margin).toBeVisible();
    await expand(margin);
    await expect(marginReplies).toHaveCount(6);
    expect(await marginReplies.allTextContents()).toEqual(
      [...REPLIES].reverse().map((reply) => expect.stringContaining(reply))
    );
    expect(
      await verticalOrder({
        box: margin.getByRole("textbox", { name: "Reply" }),
        first: marginReplies.first(),
        root: margin.getByText(ROOT).first(),
      })
    ).toEqual(["root", "box", "first"]);
  } finally {
    await alice.close();
  }
});

function footReplies(page: Page): Locator {
  return inboxPane(page).locator("[data-held-foot] [data-foot-replies]");
}

async function expectOrderAndHeldBox(
  page: Page,
  body: Locator,
  expected: readonly string[],
  what: string
): Promise<void> {
  await openFootConversation(inboxPane(page).locator("[data-held-foot]"));
  const replies = footReplies(page);
  const { box: inReplies, ...atFoot } = collapsedParts(
    replies,
    4,
    replies.getByRole("textbox", { name: "Reply" })
  );
  const parts = { ...atFoot, root: body.getByText(ROOT).first() };
  expect(await verticalOrder(parts), what).toEqual(expected);
  await expect(
    body.getByRole("textbox", { name: "Reply" }),
    `${what}: a Reply box among the thread's turns`
  ).toHaveCount(0);
  await expect(inReplies, `${what}: a Reply box among the replies at the foot`).toHaveCount(0);
  const boxes = inboxPane(page).getByRole("textbox", { name: "Reply" });
  await expect(boxes, `${what}: the column's Reply boxes`).toHaveCount(1);
  await expect(boxes, what).toBeVisible();
  expect(
    await boxes.evaluate((box) => box.closest("[data-held-foot]") !== null),
    `${what}: its box stands in the foot held at the column's bottom`
  ).toBe(true);
}

test("the Inbox's pane, its reading view and the drawer's card read a thread in the chosen order, and keep it over a reload", async ({
  browser,
}) => {
  const scene = await seedThreads();
  await readThrough(scene.commentIssue, scene.comment, 4);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    const id = replyRowId(scene.comment);

    await setThreadOrder(page, "oldest");
    let body = await openInPane(page, id);
    await expectOrderAndHeldBox(
      page,
      body,
      ["root", "fold", "reply-5", "reply-6"],
      "the pane, oldest first"
    );
    expect(
      await footReplies(page).evaluate((replies, text) => {
        const fifth = [...replies.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]")].find(
          (turn) => (turn.textContent ?? "").includes(text)
        );
        if (fifth === undefined) return false;
        const box = replies.getBoundingClientRect();
        const rect = fifth.getBoundingClientRect();
        return rect.bottom > box.top && rect.top < box.bottom;
      }, REPLIES[4] ?? "")
    ).toBe(true);

    await setThreadOrder(page, "newest");
    body = await openInPane(page, id);
    const newest = ["root", "reply-6", "reply-5", "fold"];
    await expectOrderAndHeldBox(page, body, newest, "the pane, newest first");

    await page.reload();
    body = await openInPane(page, id);
    await expectOrderAndHeldBox(page, body, newest, "the pane, newest first, after a reload");

    await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    await page.goto("/");
    await selectRow(page, id);
    body = inboxPane(page).locator("[data-inbox-thread-body]");
    await expect(page.getByTestId("inbox-reading-view")).toBeVisible();
    await expectOrderAndHeldBox(page, body, newest, "the reading view, newest first");
    await openAgents(page);
    await page.keyboard.press("i");
    const card = drawer(page).locator(`[data-inbox-row="${id}"] [data-inbox-thread-body]`);
    await expect(card).toBeVisible();
    expect(
      await verticalOrder(collapsedParts(card, 4, card.getByRole("textbox", { name: "Reply" })))
    ).toEqual(["root", "box", "reply-6", "reply-5", "fold"]);
  } finally {
    await alice.close();
  }
});

test("an unread reply is never folded: with 3 to 6 unread the fold holds only 1 and 2", async ({
  browser,
}) => {
  const scene = await seedThreads();
  await readThrough(scene.commentIssue, scene.comment, 2);
  const { rows } = await listMyReplies({ kind: INBOX_THREAD_KINDS, state: "unread" });
  expect(rows?.find((row) => row.thread_id === scene.comment)?.unread_count).toBe(4);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    await setThreadOrder(page, "oldest");
    const body = await openInPane(page, replyRowId(scene.comment));
    await openFootConversation(inboxPane(page).locator("[data-held-foot]"));
    const replies = footReplies(page);
    await expect(replies.getByRole("button", { name: "Show 2 earlier replies" })).toBeVisible();
    await expect(body.locator("[data-inbox-thread-turn]")).toHaveCount(1);
    await expect(body.locator("[data-inbox-thread-turn]")).toContainText(ROOT);
    await expect(replies.locator("[data-inbox-thread-turn]")).toHaveCount(4);
    for (const reply of REPLIES.slice(2)) {
      await expect(replies.getByText(reply)).toBeVisible();
    }
    await expect(body.getByText(REPLIES[1] ?? "")).toHaveCount(0);
    await expect(replies.getByText(REPLIES[1] ?? "")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
