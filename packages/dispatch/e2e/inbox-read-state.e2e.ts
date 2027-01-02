/** @stack real reading writes the read mark and the row is re-read */
import type { Locator, Page } from "@playwright/test";

import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject, listMyReplies } from "./api";
import { paintedBox } from "./frames";
import { inboxPane, paneScroller, selectedRow, selectRow } from "./inbox-pane";
import {
  asSession,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
  unreadThreadRows,
} from "./inbox-threads";
import { pauseClock } from "./page-clock";
import { hasReadingPane } from "./reading-pane";
import { spendPageClock } from "./round-trips";
import { setHidden } from "./shell";
import { expect, test } from "./test";
import { asUser } from "./users";

const lines = (count: number, of: string) =>
  Array.from({ length: count }, (_, index) => `Line ${index + 1} of the ${of}.`).join("\n\n");

const LONG_REPLY = lines(40, "replay answer");

const isUnread = async (thread: string): Promise<boolean> =>
  ((await listMyReplies({ state: "unread" })).rows ?? []).some((row) => row.thread_id === thread);

// SLOW(>=2s): two threads seeded, a long reply scrolled through for real seconds, a reload.
test("a reply taller than the reading pane is marked read by reading it, and its row stays", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(issue.key, "Why does it give up?", LONG_REPLY);
  const other = await seedCommentThread(
    issue.key,
    "And how far back does the replay look?",
    "One hour, then it gives up."
  );
  expect(await unreadThreadRows()).toBe(2);
  expect(await isUnread(thread)).toBe(true);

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

    const pane = await reply.boundingBox();
    expect(pane).not.toBeNull();
    await expect
      .poll(
        async () => {
          await page.mouse.move((pane?.x ?? 0) + 10, 400);
          await page.mouse.wheel(0, 300);
          return await isUnread(thread);
        },
        { intervals: [1200], timeout: 12_000 }
      )
      .toBe(false);
    await expect(row.locator("[aria-label='Unread']")).toHaveCount(0);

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

async function openOnPausedClock(page: Page, question: string, reply: string, earlier?: string) {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(issue.key, question, earlier ?? reply);
  if (earlier !== undefined) {
    await createComment(issue.key, { body: reply, reply_to: thread }, asSession(THREAD_SESSION));
  }
  const other = await seedCommentThread(issue.key, "How far back does it look?", "One hour.");
  await page.clock.install();
  await page.goto("/");
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", replyRowId(other));
  await pauseClock(page);
  await selectRow(page, replyRowId(thread));
  const answer = inboxPane(page)
    .locator("[data-inbox-thread-turn]")
    .filter({ hasText: reply.split("\n")[0] });
  const line = inboxPane(page).locator("[data-held-foot] [data-foot-line]");
  await expect
    .poll(async () => {
      await page.clock.runFor(16);
      if ((await line.isVisible()) && (await line.getAttribute("aria-expanded")) === "false") {
        await line.click();
      }
      return answer.isVisible();
    })
    .toBe(true);
  return { answer, thread };
}

async function expectStaysUnread(page: Page, thread: string, message: string): Promise<void> {
  for (let round = 0; round < 3; round += 1) {
    await spendPageClock(page, DWELL_MS, () => isUnread(thread), true, message);
  }
}

async function expectMarkedRead(page: Page, thread: string, message: string): Promise<void> {
  await expect
    .poll(
      async () => {
        await page.clock.runFor(DWELL_MS);
        return isUnread(thread);
      },
      { message }
    )
    .toBe(false);
}

// SLOW(>=2s): two threads seeded, and the server asked after each second of the page's clock.
test("an answer in sight in a tab put in the background stays unread until the tab is shown again", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { answer, thread } = await openOnPausedClock(
      page,
      "Why does it give up?",
      "After three tries."
    );
    await expect(answer).toBeInViewport({ ratio: 1 });
    await paintedBox(answer);
    await page.clock.runFor(400);
    await setHidden(page, true);
    await expectStaysUnread(page, thread, "the answer was marked read in a hidden tab");

    await setHidden(page, false);
    await spendPageClock(
      page,
      DWELL_MS - 100,
      () => isUnread(thread),
      true,
      "the answer was marked read before a whole second in the tab shown again"
    );
    await expectMarkedRead(page, thread, "the answer in the tab shown again was not marked read");
  } finally {
    await context.close();
  }
});

async function scrollToShare(
  page: Page,
  answer: Locator,
  share: number,
  scroller: Locator = paneScroller(page)
): Promise<void> {
  const pane = await scroller.boundingBox();
  if (pane === null) throw new Error("the Inbox drew no reading pane");
  await page.mouse.move(pane.x + pane.width / 2, pane.y + pane.height / 2);
  await expect
    .poll(async () => {
      const room = await scroller.evaluate((element) => ({
        height: element.clientHeight,
        top: element.getBoundingClientRect().top,
      }));
      const box = await paintedBox(answer);
      if (box === null) throw new Error("the pane draws no answer");
      const off = Math.round(box.y - room.top - (1 - share) * room.height);
      if (Math.abs(off) > 2) await page.mouse.wheel(0, off);
      return Math.abs(off);
    })
    .toBeLessThanOrEqual(2);
}

// SLOW(>=2s): an earlier reply and an answer of 600 paragraphs drawn at the foot and scrolled there, and the server asked after each second.
test("an answer many panes tall is marked read where a scroll leaves it most of the room of the replies at the foot", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { answer, thread } = await openOnPausedClock(
      page,
      lines(40, "question"),
      lines(600, "answer"),
      lines(20, "earlier reply")
    );
    const room = await paneScroller(page).evaluate((element) => element.clientHeight);
    expect(
      ((await paintedBox(answer))?.height ?? 0) / 20,
      "a twentieth of the answer is taller than the pane"
    ).toBeGreaterThan(room);
    const replies = inboxPane(page).locator("[data-held-foot] [data-foot-replies]");

    await scrollToShare(page, answer, -0.1, replies);
    await scrollToShare(page, answer, 0.7, replies);
    await expectStaysUnread(
      page,
      thread,
      "the answer was marked read at 70 % of the replies' room"
    );
    await scrollToShare(page, answer, 0.8, replies);
    await expectMarkedRead(
      page,
      thread,
      "the answer at 80 % of the replies' room was not marked read"
    );
  } finally {
    await context.close();
  }
});
