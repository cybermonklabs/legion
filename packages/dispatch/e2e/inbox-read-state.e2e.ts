/** @stack real reading writes the read mark and the row is re-read */
import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, listMyReplies } from "./api";
import { drawer, peekTrigger } from "./inbox-drawer";
import { selectedRow, selectRow } from "./inbox-pane";
import {
  agentRowId,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
  unreadThreadRows,
} from "./inbox-threads";
import { offlineBeforeAnswer, retryOffline } from "./offline-writes";
import { runPast } from "./page-clock";
import { hasReadingPane } from "./reading-pane";
import { expect, test } from "./test";
import { asUser } from "./users";

/**
 * Reading a thread in the Inbox marks it read (INFRA-450, A7): "a thread is marked when its
 * newest message has been on screen, in the pane or on a card ... three quarters of the message
 * visible for one second, or, for a message taller than the screen, the message filling three
 * quarters of the screen for one second". The row stays where it is, drawn as read: a thread
 * leaves the Inbox only when the reader dismisses it (`e2e/inbox-dismiss.e2e.ts`).
 *
 * The reading pane is an inner scroller about 200 px shorter than the window, so a reply taller
 * than the pane can never cover three quarters of the *window*: at the suite's own viewport
 * (`Desktop Chrome`, 1280x720) the pane is 519 px tall and the rule asks for 540 px. A reader who
 * scrolls such a reply through the pane for as long as they like never clears its row, which is
 * the complaint this issue exists to answer.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** A reply far taller than the reading pane at any window height the suite runs at. */
const LONG_REPLY = Array.from(
  { length: 40 },
  (_, index) => `Line ${index + 1} of the replay answer.`
).join("\n\n");

// @pr: The read mark's own row: reading a reply taller than the pane marks it read and leaves its row in the list.
test("a reply taller than the reading pane is marked read by reading it, and its row stays @pr", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(issue.key, "Why does it give up?", LONG_REPLY);
  // A second thread, so the selection has somewhere to move once the long one has been read.
  const other = await seedCommentThread(
    issue.key,
    "And how far back does the replay look?",
    "One hour, then it gives up."
  );
  expect(await unreadThreadRows()).toBe(2);
  // Whether the long thread itself is still unread. The other row is read as soon as the column
  // draws it, so the count of every unread thread would not say which of the two this is about.
  const longUnread = async (): Promise<boolean> =>
    ((await listMyReplies({ state: "unread" })).rows ?? []).some((row) => row.thread_id === thread);
  expect(await longUnread()).toBe(true);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    const row = page.locator(`[data-inbox-row="${replyRowId(thread)}"]`);
    await expect(row).toBeVisible();
    test.skip(!hasReadingPane(page), "the reading pane is this row's subject");
    await row.locator("time").first().click();
    await expect(row).toHaveAttribute("data-inbox-selected", "true");
    const reply = page.locator("[data-inbox-thread-turn]").last();
    await expect(reply).toBeVisible();

    // The reader scrolls the reply through the pane, a part of a screen at a time, pausing on
    // each - the dwell the read mark asks for, given ten times over. The poll is both halves of
    // that: each attempt moves the wheel once, and the 1,200 ms between attempts is the pause
    // the mark asks a reader for, so the row ends on the mark rather than on a count of turns.
    const pane = await reply.boundingBox();
    expect(pane).not.toBeNull();
    await expect
      .poll(
        async () => {
          await page.mouse.move((pane?.x ?? 0) + 10, 400);
          await page.mouse.wheel(0, 300);
          return await longUnread();
        },
        { intervals: [1200], timeout: 12_000 }
      )
      .toBe(false);
    await expect(row.locator("[aria-label='Unread']")).toHaveCount(0);

    // The row stays where it stood, drawn as read: only a dismiss takes a thread out of the
    // Inbox. The selection moves to the other row, and a reload reads both rows back.
    await selectRow(page, replyRowId(other));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", replyRowId(other));
    await expect(row).toBeVisible();
    await expect(row.locator("[aria-label='Unread']")).toHaveCount(0);
    await page.reload();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
    await expect(row).toBeVisible();
    await expect(row.locator("[aria-label='Unread']")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

/** What a thread card says when the read of the reader's replies after its Mark read has not
 *  settled, before why (`REPLIES_NOT_LOADED`, web/src/features/inbox/ThreadRowCard.tsx). A copy,
 *  since that module cannot load in Node: it reaches `features/doc/schema.ts`, whose JSON import
 *  carries no `type: "json"` attribute. */
const REPLIES_NOT_LOADED = "Could not load your replies.";

// SLOW(>=2s): seeds an Agent thread, opens the Inbox drawer and runs the page's clock past the
// 30 s read bound twice.
// A thread card's Mark read is held through the read of the reader's replies that draws the row
// as read. The write lands, and the browser is offline before the page has its answer, so that
// read is one TanStack pauses and never answers. The card is the Inbox drawer's, which draws
// every thread row as a card (`ThreadRowCard`). Mark read is let go at the read bound
// (`REQUEST_DEADLINE_MS`), the card says why, in the line its Retry is in, and that Retry reads
// the replies again under the same bound without marking again; back online, the read lands, the
// line goes and the card is drawn read. A hold that outlives that bound fails the first
// assertion after the jump past it: that Mark read no longer reads "Marking read…", disabled.
test("Mark read on a thread card is released within the read bound while the page is offline, says why, and tries again", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const thread = await seedAgentThread({
    body: "Is the replay budget spent?",
    replies: ["Spent at the hour mark."],
  });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The card draws no message to dwell on: its conversation's read fails. The dwell's own read
    // mark (`useMarkShownRepliesRead`) is the same `PUT` as Mark read's, and would mark the
    // thread read before the press.
    await page.route(`**/api/v1/agents/${THREAD_SESSION.session_id}/messages`, (route) =>
      route.fulfill({ json: { error: "Not read in this row" }, status: 500 })
    );
    // Mark read reaches Dispatch and lands. The browser is offline before the page has its
    // answer, so the read of the replies that answer starts is one the browser cannot send; the
    // answer is let through as soon as it comes.
    const mark = await offlineBeforeAnswer(
      page,
      `**/api/v1/me/agents/${THREAD_SESSION.session_id}/state`,
      "PUT"
    );
    mark.land();
    await page.clock.install();
    await page.goto("/agents");
    // The rail's count of new replies. Mark read's answer stores the session's state, which
    // takes it away, in the call that then begins the hold through the read
    // (`ThreadRowCard`'s `onSuccess`): once it has gone, the bound is running.
    const newReply = page.locator('a[href="/agents"]').getByText("New reply 1", { exact: true });
    await expect(newReply).toBeVisible();
    await peekTrigger(page).click();
    const card = drawer(page).locator(`[data-inbox-row="${agentRowId(thread)}"]`);
    const markRead = card.getByRole("button", { name: /^Mark(ing)? read/ });
    const unread = card.locator("[aria-label='Unread']");
    const line = card.getByRole("alert").filter({ hasText: REPLIES_NOT_LOADED });
    const reason = `${REPLIES_NOT_LOADED} ${NETWORK_ERROR_MESSAGE}.`;
    await expect(unread).toHaveCount(1);
    await expect(markRead).toHaveText("Mark read");
    try {
      await markRead.click();
      await expect(newReply).toHaveCount(0);
      await expect(markRead).toHaveText("Marking read…");
      await expect(markRead).toBeDisabled();

      // The bound is the request deadline from the answer (`REQUEST_DEADLINE_MS`,
      // web/src/api/client.ts), which the page's own clock runs.
      await runPast(page, REQUEST_DEADLINE_MS);
      await expect(markRead, "Mark read is still held past the read bound").toBeEnabled();
      await expect(markRead).toHaveText("Mark read");
      await retryOffline(page, line, reason, "aria-disabled");
    } finally {
      await context.setOffline(false);
    }

    // Back online, the read lands: the line goes, and the card is drawn read. Retry read the
    // replies again and marked nothing again.
    await expect(line).toHaveCount(0);
    await expect(unread).toHaveCount(0);
    expect(mark.sent()).toBe(1);
  } finally {
    await context.close();
  }
});
