/** @stack real dismiss, mute and restore writes, bulk requests, refusals and reloads */
import { INBOX_DISMISSED_PAGE, type InboxDismissSeen, inboxThreadRow } from "@legion/contracts";
import type { MyRepliesResponse } from "../web/src/api/types";
import { GROUP_PAGE } from "../web/src/features/inbox/InboxGroups";

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  dismissInbox,
  listMyReplies,
  patchIssue,
} from "./api";
import { isDismissedPage } from "./dismissed-seed";
import { row } from "./dismissed-view";
import { controlRow } from "./filters";
import { drawnBox } from "./head-note";
import { drawer, peekTrigger } from "./inbox-drawer";
import { pressDone, typeFilterCount } from "./inbox-filter";
import {
  headControls,
  inboxList,
  inboxPane,
  openCardMore,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import {
  agentRowId,
  asSession,
  COMPACT_VIEWPORT_WIDTH,
  expectInboxCount,
  expectSidebarInboxCount,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedBulkReplyThreads,
  seedCommentThread,
  THREAD_SESSION,
  unreadThreadRows,
} from "./inbox-threads";
import { distinctKeys, watchWrites } from "./keyed-writes";
import { commentWithBody } from "./margin-helpers";
import { SPLIT_WIDTH } from "./reading-pane";
import { refusePosts, WRITE_REFUSED } from "./sends";
import { type BrowserContext, expect, type Locator, type Page, type Request, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const DISMISS_PATH = "/api/v1/me/inbox/dismiss";
const DISMISS_ROUTE = `**${DISMISS_PATH}`;
const MUTE_PATH = "/api/v2/me/inbox/mute";

const REPLY_SUBJECT = "How far back does a replay go?";

interface Seeded {
  readonly agent: string;
  readonly ask: string;
  readonly issueKey: string;
  readonly reply: string;
}

async function seedInbox(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asked = await createIssue({ project: "CORE", title: "Lease handover" });
  await patchIssue(asked.key, { priority: 2 });
  const ask = await createAsk(asked.key, { question: "Ship the lease handover?" }, asSession());
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  await patchIssue(issue.key, { priority: 2 });
  const reply = await seedCommentThread(issue.key, REPLY_SUBJECT, "One hour, then it gives up.");
  const agent = await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] });
  expect(await unreadThreadRows()).toBe(1);
  return { agent, ask: ask.id, issueKey: issue.key, reply };
}

async function inboxPage(context: BrowserContext, address = "/"): Promise<Page> {
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
  await holdReadMarks(page);
  await page.goto(address);
  return page;
}

async function bandHeadings(page: Page): Promise<string[]> {
  return inboxList(page)
    .locator("h2 button")
    .evaluateAll((nodes) => nodes.map((node) => (node.textContent ?? "").trim()));
}

function watchDismisses(page: Page) {
  return watchWrites(page, "POST", DISMISS_PATH);
}

function nextDismiss(page: Page): Promise<Request> {
  return page.waitForRequest(
    (request) => request.method() === "POST" && new URL(request.url()).pathname === DISMISS_PATH
  );
}

async function dismissedThreads(): Promise<number> {
  let counted = 0;
  let cursor: string | undefined;
  do {
    const page = await listMyReplies({ cursor, kind: ["reply", "agent"], state: "dismissed" });
    counted += (page.rows ?? []).length;
    cursor =
      page.next_cursor === undefined || page.next_cursor === "" ? undefined : page.next_cursor;
  } while (cursor !== undefined);
  return counted;
}

async function inboxThreads(): Promise<number> {
  return (await listMyReplies({ kind: ["reply", "agent"], state: "inbox" })).total;
}

async function seenReplies(): Promise<Record<string, InboxDismissSeen>> {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  return Object.fromEntries(
    (rows ?? [])
      .map(inboxThreadRow)
      .map((row) => [
        row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id),
        row.kind === "agent"
          ? { newest_reply: row.reply.id, unread_replies: row.unread_reply_ids }
          : { version: row.version },
      ])
  );
}

test("a Reply thread and an Agent thread read in the pane stay in the list after a reload", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    const replyRow = page.locator(`[data-inbox-row="${replyRowId(seeded.reply)}"]`);
    const agentRow = page.locator(`[data-inbox-row="${agentRowId(seeded.agent)}"]`);
    await expect(rows).toHaveCount(3);
    await expectSidebarInboxCount(page, 3);

    await selectRow(page, replyRowId(seeded.reply));
    await expect(
      inboxPane(page).getByText("One hour, then it gives up.", { exact: true })
    ).toBeVisible();
    await expect(replyRow.locator("[aria-label='Unread']")).toHaveCount(0);
    await selectRow(page, agentRowId(seeded.agent));
    await expect(inboxPane(page).getByText("Green.", { exact: true })).toBeVisible();
    await expect(agentRow.locator("[aria-label='Unread']")).toHaveCount(0);
    await expect.poll(async () => unreadThreadRows()).toBe(0);
    await expectSidebarInboxCount(page, 1);

    await page.reload();
    await expect(rows).toHaveCount(3);
    await expect(replyRow).toBeVisible();
    await expect(agentRow).toBeVisible();
    await expect(page.locator("[data-inbox-row] [aria-label='Unread']")).toHaveCount(0);
    expect(await inboxThreads()).toBe(2);
    expect(await dismissedThreads()).toBe(0);
  } finally {
    await alice.close();
  }
});

test("the row's Dismiss takes a thread out of the list, the counts and the Inbox number, and the selection moves on", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const posted = watchDismisses(page);
    const rows = page.locator("[data-inbox-row]");
    const replyRow = page.locator(`[data-inbox-row="${replyRowId(seeded.reply)}"]`);
    await expect(rows).toHaveCount(3);
    await expectSidebarInboxCount(page, 3);
    expect(await bandHeadings(page)).toEqual(["P2 (2)", "No priority (1)"]);
    expect(await typeFilterCount(page, "Threads")).toBe(2);

    await selectRow(page, replyRowId(seeded.reply));
    const control = page.locator(`[data-inbox-dismiss="${replyRowId(seeded.reply)}"]`);
    await expect(control).toHaveCount(2);
    await expect(control.first()).toHaveAttribute("aria-label", `Dismiss: ${REPLY_SUBJECT}`);
    await expect(control.first()).toHaveText("Dismiss");

    const seen = await seenReplies();
    const sent = nextDismiss(page);
    await control.first().click();
    await page.mouse.move(0, 0);
    expect((await sent).postDataJSON()).toEqual({
      seen_replies: { [replyRowId(seeded.reply)]: seen[replyRowId(seeded.reply)] },
      threads: [replyRowId(seeded.reply)],
    });
    await expect(replyRow).toHaveCount(0);
    await expect(rows).toHaveCount(2);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seeded.ask);
    await expectSidebarInboxCount(page, 2);

    expect(await bandHeadings(page)).toEqual(["P2 (1)", "No priority (1)"]);
    expect(await typeFilterCount(page, "Threads")).toBe(1);

    await expect.poll(async () => dismissedThreads()).toBe(1);
    expect(await inboxThreads()).toBe(1);
    expect(distinctKeys(posted)).toEqual([expect.any(String)]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Seed a real Inbox, switch views, reload, and read back both session replies.
test("a muted thread stays out of the Inbox until Move to Inbox @phone", async ({
  browser,
  isMobile,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = isMobile ? await alice.newPage() : await inboxPage(alice);
    if (isMobile) {
      await page.setViewportSize({ height: 844, width: 390 });
      await holdReadMarks(page);
      await page.goto("/");
    }
    const id = replyRowId(seeded.reply);
    const thread = row(page, id);
    await expect(thread).toBeVisible();
    await expectInboxCount(page, 3);
    const seen = await seenReplies();
    const posted = watchWrites(page, "POST", MUTE_PATH);
    const sent = page.waitForRequest(
      (request) => request.method() === "POST" && new URL(request.url()).pathname === MUTE_PATH
    );
    if (isMobile) {
      await selectRow(page, id);
      await openCardMore(await headControls(page));
      await readingView(page)
        .getByRole("menuitem", { name: `Mute: ${REPLY_SUBJECT}` })
        .click();
    } else {
      await selectRow(page, id);
      await inboxPane(page)
        .getByRole("button", { name: `Mute: ${REPLY_SUBJECT}` })
        .click();
    }
    await page.mouse.move(0, 0);
    expect((await sent).postDataJSON()).toEqual({
      seen_replies: { [id]: seen[id] },
      threads: [id],
    });
    await expect.poll(dismissedThreads).toBe(1);
    expect(distinctKeys(posted)).toEqual([expect.any(String)]);

    await createComment(
      seeded.issueKey,
      { body: "Two hours from tonight.", reply_to: seeded.reply },
      asSession()
    );
    await page.goto("/?show=done");
    await expect(thread.getByText("Muted", { exact: true })).toBeVisible();
    if (isMobile) {
      await page.getByRole("button", { name: "Open navigation" }).click();
      await expectSidebarInboxCount(page, 2);
      await page.getByRole("button", { name: "Close navigation" }).click();
    } else {
      await expectInboxCount(page, 2);
    }
    const { rows } = await listMyReplies({ kind: ["reply"], state: "dismissed" });
    expect(rows).toEqual([
      expect.objectContaining({
        thread_id: seeded.reply,
        muted: true,
        unread: false,
        unread_count: 0,
        reply: expect.objectContaining({ first_line: "Two hours from tonight." }),
      }),
    ]);
    await thread.getByRole("button", { name: `Move to Inbox: ${REPLY_SUBJECT}` }).click();
    await page.mouse.move(0, 0);
    await expect.poll(dismissedThreads).toBe(0);
    await page.goto("/");
    await expect(thread).toBeVisible();
    await expect(thread.getByText("Muted", { exact: true })).toHaveCount(0);
    await createComment(
      seeded.issueKey,
      { body: "Three hours from tomorrow.", reply_to: seeded.reply },
      asSession()
    );
    await expect(thread.locator("[aria-label='Unread']")).toHaveCount(1);
    await expectInboxCount(page, 3);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Seed a dismissed row and read the write and selected row back through Done.
test("m mutes an already dismissed thread and keeps it selected in Done", async ({ browser }) => {
  const seeded = await seedInbox();
  const id = replyRowId(seeded.reply);
  const seen = await seenReplies();
  const dismissed = await dismissInbox({ seen_replies: { [id]: seen[id] }, threads: [id] });
  expect(dismissed.dismissed).toBe(1);
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice, "/?show=done");
    const thread = row(page, id);
    await selectRow(page, id);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
    await expect(thread.getByText("Muted", { exact: true })).toHaveCount(0);
    const writes = watchWrites(page, "POST", MUTE_PATH);
    await page.keyboard.press("m");
    await expect(thread.getByText("Muted", { exact: true })).toBeVisible();
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
    await expect(thread.getByRole("button", { name: /^Move to Inbox/ })).toBeEnabled();
    expect(writes.map(({ input }) => input)).toEqual([
      { seen_replies: { [id]: seen[id] }, threads: [id] },
    ]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Read a seeded thread in the desktop pane and mute it in the drawer over its issue.
test("the desktop pane and the Inbox drawer offer the same Mute action, and the row leaves it to the pane", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const id = replyRowId(seeded.reply);
    await selectRow(page, id);
    const mute = { name: `Mute: ${REPLY_SUBJECT}` };
    await expect(inboxPane(page).getByRole("button", mute)).toBeVisible();
    const actions = row(page, id).locator("[data-inbox-row-actions] button");
    await expect(actions).toHaveCount(2);
    expect(
      await actions.evaluateAll((buttons) => buttons.map((b) => b.getAttribute("aria-label")))
    ).toEqual([expect.stringMatching(/^Copy /), `Dismiss: ${REPLY_SUBJECT}`]);
    await page.goto(`/issues/${seeded.issueKey}`);
    await peekTrigger(page).click();
    const opened = drawer(page);
    const drawn = opened.locator(`[data-inbox-row="${id}"]`);
    await expect(drawn).toBeVisible();
    await drawn.getByRole("button", mute).click();
    await page.mouse.move(0, 0);
    await expect.poll(dismissedThreads).toBe(1);
    await expect(drawn).toHaveCount(0);
    await expect(opened).toBeVisible();
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.issueKey}$`));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Seed a real Inbox and mute the selected thread from the reading column's More.
test("at the split width the reading column's More holds the thread's Mute", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await holdReadMarks(page);
    await page.goto("/");
    const id = replyRowId(seeded.reply);
    await expect(row(page, id)).toBeVisible();
    const seen = await seenReplies();
    await selectRow(page, id);
    const writes = watchWrites(page, "POST", MUTE_PATH);
    await (await headControls(page))
      .getByRole("button", { name: `Mute: ${REPLY_SUBJECT}` })
      .click();
    await expect.poll(dismissedThreads).toBe(1);
    expect(writes.map(({ input }) => input)).toEqual([
      { seen_replies: { [id]: seen[id] }, threads: [id] },
    ]);
    const { rows } = await listMyReplies({ kind: ["reply"], state: "dismissed" });
    expect(rows).toEqual([expect.objectContaining({ thread_id: seeded.reply, muted: true })]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Seed a real Inbox at 390 px and read a row's controls and its reading view's More.
test("on a phone a row leaves Mute to its reading view's More and keeps its title's room @phone", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    await holdReadMarks(page);
    await page.goto("/");
    const id = replyRowId(seeded.reply);
    const thread = row(page, id);
    await expect(thread).toBeVisible();
    const actions = thread.locator("[data-inbox-row-actions] button");
    await expect(actions).toHaveCount(2);
    expect(
      await actions.evaluateAll((buttons) => buttons.map((b) => b.getAttribute("aria-label")))
    ).toEqual([expect.stringMatching(/^Copy /), `Dismiss: ${REPLY_SUBJECT}`]);
    await expect(thread.locator("[data-inbox-mute]")).toHaveCount(0);
    await selectRow(page, id);
    await openCardMore(await headControls(page));
    await expect(
      readingView(page).getByRole("menuitem", { name: `Mute: ${REPLY_SUBJECT}` })
    ).toBeEnabled();
  } finally {
    await alice.close();
  }
});

function cardHead(card: Locator): Locator {
  return card.locator("[data-ask-card-head]").first();
}

function headLines(card: Locator): Promise<number> {
  return cardHead(card).evaluate((head) => {
    const middles: number[] = [];
    const walker = document.createTreeWalker(head, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      const box = parent?.getBoundingClientRect();
      if ((node.textContent ?? "").trim() === "" || box === undefined || box.width <= 1) continue;
      if (parent !== null && !parent.checkVisibility()) continue;
      if (parent !== null && parent.closest("[data-ask-head-refusal]") !== null) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const rect of range.getClientRects()) {
        if (rect.width > 1 && rect.height > 1) middles.push(rect.top + rect.height / 2);
      }
    }
    middles.sort((a, b) => a - b);
    let lines = 0;
    let last = Number.NEGATIVE_INFINITY;
    for (const middle of middles) {
      if (middle - last > 4) {
        lines += 1;
        last = middle;
      }
    }
    return lines;
  });
}

async function openThreadCard(page: Page, width: number, id: string): Promise<Locator> {
  await page.setViewportSize({ height: width < 768 ? 844 : 900, width });
  await page.goto("/");
  await selectRow(page, id);
  const card = await headControls(page);
  await expect(cardHead(card), `at ${width} px the open thread's head`).toBeVisible();
  return card;
}

const HEAD_LINES: Readonly<Record<number, number>> = { 390: 1, 1024: 2, 1440: 2 };

// SLOW(>=2s): a real Inbox seeded, then one thread's head read at three widths.
test("the open thread's head holds Mute beside Dismiss where the band has room and in its More where it has not, and keeps its line count", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    const id = replyRowId(seeded.reply);
    const mute = { name: `Mute: ${REPLY_SUBJECT}` };
    for (const width of [1440, 1024, 390]) {
      const at = `at ${width} px`;
      const card = await openThreadCard(page, width, id);
      const head = cardHead(card);
      const dismiss = head.locator(`[data-inbox-dismiss="${id}"]`);
      await expect(dismiss, `${at} the head's Dismiss`).toBeVisible();
      const inBand = head.locator(`[data-inbox-mute="${id}"]:not([data-ask-more-menu] *)`);
      if (width < 768) {
        await expect(inBand, `${at} Mute out of the head band`).toHaveCount(0);
        const menu = await openCardMore(card);
        await expect(
          menu.getByRole("menuitem", mute),
          `${at} Mute as a row of the head's More`
        ).toBeEnabled();
        await page.keyboard.press("Escape");
        await expect(head.locator("[data-ask-more]")).toHaveAttribute("aria-expanded", "false");
      } else {
        await expect(inBand, `${at} Mute in the head band`).toBeVisible();
        await expect(inBand, `${at} Mute's name`).toHaveAccessibleName(mute.name);
        await expect(inBand, `${at} Mute's word`).toHaveText("Mute");
        const muteBox = await drawnBox(inBand, `${at} Mute`);
        const dismissBox = await drawnBox(dismiss, `${at} Dismiss`);
        expect(muteBox.right, `${at} Mute stands before Dismiss`).toBeLessThanOrEqual(
          dismissBox.left
        );
        expect(
          Math.abs(muteBox.top + muteBox.height / 2 - (dismissBox.top + dismissBox.height / 2)),
          `${at} Mute on Dismiss's line`
        ).toBeLessThanOrEqual(2);
        const menu = await openCardMore(card);
        await expect(
          menu.getByRole("menuitem", { name: /^Mute: / }),
          `${at} no Mute row in the head's More`
        ).toHaveCount(0);
        await page.keyboard.press("Escape");
        await expect(head.locator("[data-ask-more]")).toHaveAttribute("aria-expanded", "false");
      }
      expect(await headLines(card), `${at} the head's lines`).toBe(HEAD_LINES[width]);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a real Inbox seeded, one thread muted from its head, then read back in Done.
test("Done says Muted in the open thread's head status place and offers no Mute there", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    const id = replyRowId(seeded.reply);
    const card = await openThreadCard(page, 1440, id);
    await cardHead(card)
      .getByRole("button", { name: `Mute: ${REPLY_SUBJECT}` })
      .click();
    await page.mouse.move(0, 0);
    await expect.poll(dismissedThreads).toBe(1);

    await page.goto("/?show=done");
    await selectRow(page, id);
    const done = cardHead(await headControls(page));
    const muted = done.locator("[data-ask-head-status] [data-inbox-muted]");
    await expect(muted, "Done's head says Muted in its status place").toHaveText("Muted");
    await expect(
      done.locator("[data-inbox-muted]"),
      "the head says Muted once, in the status place alone"
    ).toHaveCount(1);
    await expect(
      done.getByRole("button", { name: `Move to Inbox: ${REPLY_SUBJECT}` }),
      "Done's head keeps Move to Inbox"
    ).toBeVisible();
    await expect(
      done.locator("[data-inbox-mute]"),
      "a muted thread's head offers no Mute"
    ).toHaveCount(0);
    const menu = await openCardMore(await headControls(page));
    await expect(
      menu.getByRole("menuitem", { name: /^Mute: / }),
      "a muted thread's More offers no Mute"
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

const MUTE_REASON = "this thread is held by a rule of the deployment, so it takes no new mute";

async function mutedOnServer(thread: string): Promise<boolean | undefined> {
  const { rows } = await listMyReplies({ kind: ["reply"], state: "dismissed" });
  const listed = (rows ?? []).find((dismissed) => dismissed.thread_id === thread);
  return listed === undefined ? undefined : listed.muted === true;
}

// SLOW(>=2s): a real Inbox seeded and one thread dismissed, then a refused mute and its Retry in Done.
test("a refused mute in Done draws its note in the open thread's head, moves nothing, and Retry mutes", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const id = replyRowId(seeded.reply);
  const seen = await seenReplies();
  expect((await dismissInbox({ seen_replies: { [id]: seen[id] }, threads: [id] })).dismissed).toBe(
    1
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    let refused = false;
    await page.route(`**${MUTE_PATH}`, async (route) => {
      if (route.request().method() !== "POST" || refused) return route.fallback();
      refused = true;
      await route.fulfill({
        json: { code: "INBOX_MUTE_HELD", error: MUTE_REASON },
        status: 400,
      });
    });
    await page.goto("/?show=done");
    await selectRow(page, id);
    const card = await headControls(page);
    const head = cardHead(card);
    await expect(head, "Done's open thread's head").toBeVisible();
    const reply = card.getByText("One hour, then it gives up.", { exact: true });
    const before = await drawnBox(reply, "the thread's first message");
    const listed = await drawnBox(row(page, id), "the thread's row");
    const lines = await headLines(card);
    await head.getByRole("button", { name: `Mute: ${REPLY_SUBJECT}` }).click();

    const note = card.locator("[data-ask-head-refusal]");
    await expect(note, "the head's note names Dispatch's reason").toContainText(MUTE_REASON);
    await expect(note, "the head's note counts the threads").toContainText(
      "Could not mute 1 thread"
    );
    await expect(note.getByRole("alert"), "the head's note is an alert").toContainText(MUTE_REASON);
    expect(refused).toBe(true);
    await expect(
      page.locator("[data-inbox-dismiss-refused]"),
      "no second note under the Inbox's bar once the head took it"
    ).toHaveCount(0);
    expect(
      await drawnBox(row(page, id), "the thread's row"),
      "the row stands where it stood"
    ).toEqual(listed);
    expect(await mutedOnServer(seeded.reply), "the thread is not muted").toBe(false);
    expect(await headLines(card), "the head's lines under its note").toBe(lines);
    expect(
      await drawnBox(reply, "the thread's first message"),
      "the refusal moved the thread's words"
    ).toEqual(before);

    await note.getByRole("button", { exact: true, name: "Retry" }).click();
    await page.mouse.move(0, 0);
    await expect.poll(() => mutedOnServer(seeded.reply)).toBe(true);
    await expect(note, "the note goes once the retry lands").toBeEmpty();
    await expect(
      head.locator("[data-ask-head-status] [data-inbox-muted]"),
      "the head says Muted once the retry lands"
    ).toHaveText("Muted");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a real Inbox seeded at 390 px, then one mute refused from the list with no card open.
test("on a phone m on a list row with no card open leaves a refused mute under the bar @phone @phone-only", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    const id = replyRowId(seeded.reply);
    const thread = row(page, id);
    await expect(thread).toBeVisible();
    await expect(readingView(page), "no card is open").toHaveCount(0);
    const refuse = await refusePosts(page, `**${MUTE_PATH}`);
    await thread.focus();
    await expect(thread).toBeFocused();
    await page.keyboard.press("m");
    refuse();

    const alert = page.locator("[data-inbox-dismiss-refused]");
    await expect(alert).toHaveRole("alert");
    await expect(alert).toHaveText(`Could not mute 1 thread: ${WRITE_REFUSED.error}.`);
    await expect(readingView(page), "the key opened no card").toHaveCount(0);
    await expect(thread, "the row stands where it stood").toBeVisible();
    expect(await dismissedThreads()).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three rows seeded, then a mark, a reply and a separate Dismiss read back from the server.
test("on a phone a row is marked from its short row, a thread's reply keeps it and another's Dismiss in the reading view its row opens @phone @phone-only", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    const askRow = page.locator(`[data-inbox-row="${seeded.ask}"]`);
    const replyRow = page.locator(`[data-inbox-row="${replyRowId(seeded.reply)}"]`);
    const agentRow = page.locator(`[data-inbox-row="${agentRowId(seeded.agent)}"]`);
    await expect(rows).toHaveCount(3);

    await askRow.getByRole("checkbox").click();
    await expect(page.getByRole("toolbar", { name: "Selected rows" })).toContainText("1 selected");
    await expect(readingView(page)).toHaveCount(0);

    await selectRow(page, replyRowId(seeded.reply));
    await assertPageFits(page);
    const composer = readingView(page).getByRole("form", { name: "Comment composer" });
    await composer.getByRole("textbox", { name: "Reply" }).fill("Two hours from tonight, then.");
    await composer.getByRole("button", { name: "Send" }).click();
    await page.mouse.move(0, 0);
    const written = await commentWithBody(
      seeded.issueKey,
      undefined,
      "Two hours from tonight, then."
    );
    expect(written.reply_to).toBe(seeded.reply);
    expect(await inboxThreads()).toBe(2);
    expect(await dismissedThreads()).toBe(0);
    await expect(readingView(page)).toHaveAttribute(
      "data-inbox-reading-row",
      replyRowId(seeded.reply)
    );
    await expect(page.locator("[data-inbox-row-left]")).toBeEmpty();
    await paneScroller(page).focus();
    await page.keyboard.press("Escape");
    await expect(readingView(page)).toHaveCount(0);
    await selectRow(page, agentRowId(seeded.agent));
    await page.mouse.move(0, 0);
    await expect(page.getByRole("toolbar", { name: "Selected rows" })).toContainText("1 selected");
    await expect(readingView(page).locator("[data-inbox-reading-bar]")).toHaveCount(0);
    const more = readingView(page).getByRole("button", { exact: true, name: "More" });
    await expect(more).toHaveCount(1);
    await expect(readingView(page).locator("[data-ask-card-head] [data-ask-more]")).toHaveCount(1);
    await expect(more).toHaveAttribute("data-ask-more", "");
    await paneScroller(page).focus();
    const sent = nextDismiss(page);
    await page.keyboard.press("e");
    expect((await sent).postDataJSON()).toMatchObject({ threads: [agentRowId(seeded.agent)] });
    await expect.poll(async () => dismissedThreads()).toBe(1);

    await paneScroller(page).focus();
    await page.keyboard.press("Escape");
    await expect(readingView(page)).toHaveCount(0);
    await expect(replyRow).toHaveCount(1);
    await expect(agentRow).toHaveCount(0);
    await expect(rows).toHaveCount(2);
    await expect(askRow.getByRole("checkbox")).toBeChecked();
    await assertPageFits(page);
  } finally {
    await alice.close();
  }
});

test("e dismisses the selected thread row, and does nothing on an Ask row, which draws no Dismiss", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const theirs = await createIssue({ project: "CORE", title: "Lease handover" });
  await patchIssue(theirs.key, { assignee: "bob", priority: 2 });
  const theirAsk = await createAsk(
    theirs.key,
    { question: "Which lease is still open?" },
    asSession()
  );
  await createComment(theirs.key, { ask_id: theirAsk.id, body: "The mirror's, I think." });
  await createComment(
    theirs.key,
    { ask_id: theirAsk.id, body: "The mirror's, until tonight." },
    asSession()
  );
  const mine = await createIssue({ project: "CORE", title: "Replay budget" });
  await patchIssue(mine.key, { priority: 2 });
  const ask = await createAsk(mine.key, { question: "Ship the replay budget?" }, asSession());

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const rows = page.locator("[data-inbox-row]");
    const askRow = page.locator(`[data-inbox-row="${ask.id}"]`);
    const replyRow = page.locator(`[data-inbox-row="${replyRowId(theirAsk.id)}"]`);
    await expect(askRow).toBeVisible();
    await expect(replyRow).toBeVisible();
    await expect(rows).toHaveCount(2);

    await selectRow(page, ask.id);
    await page.mouse.move(0, 0);
    await expect(page.locator(`[data-inbox-dismiss="${ask.id}"]`)).toHaveCount(0);
    await page.keyboard.press("e");
    await expect(rows).toHaveCount(2);
    expect(await dismissedThreads()).toBe(0);

    await selectRow(page, replyRowId(theirAsk.id));
    await page.mouse.move(0, 0);
    await expect(page.locator(`[data-inbox-dismiss="${replyRowId(theirAsk.id)}"]`)).toHaveCount(2);
    await page.keyboard.press("e");
    await expect(replyRow).toHaveCount(0);
    await expect(rows).toHaveCount(1);
    await expect.poll(async () => dismissedThreads()).toBe(1);
    await expect(askRow).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("three thread rows picked with x go out together in one bulk Dismiss", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  await patchIssue(issue.key, { priority: 2 });
  const threads: string[] = [];
  for (const question of [
    "How far back does a replay go?",
    "What stops a replay early?",
    "Who widens the replay window?",
    "Where is the replay log kept?",
  ]) {
    threads.push(await seedCommentThread(issue.key, question, `About: ${question}`));
  }
  expect(await unreadThreadRows()).toBe(4);

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const posted = watchDismisses(page);
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(4);

    const drawn = await rows.evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
    );
    const picked = drawn.slice(0, 3);
    await selectRow(page, picked[0] ?? "");
    await page.mouse.move(0, 0);
    await selectedRow(page).focus();
    for (let index = 0; index < picked.length; index += 1) {
      if (index > 0) await page.keyboard.press("j");
      await page.keyboard.press("x");
    }

    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("3 selected");
    const dismiss = bar.getByRole("button", { name: "Dismiss selected threads" });
    await expect(dismiss).toBeVisible();

    const seen = await seenReplies();
    const sent = nextDismiss(page);
    await dismiss.click();
    const body = (await sent).postDataJSON() as {
      seen_replies?: Record<string, InboxDismissSeen>;
      threads?: string[];
    };
    expect(new Set(body.threads)).toEqual(new Set(picked));
    expect(body.seen_replies).toEqual(Object.fromEntries(picked.map((id) => [id, seen[id]])));
    for (const id of picked) {
      await expect(page.locator(`[data-inbox-row="${id}"]`)).toHaveCount(0);
    }
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toHaveAttribute("data-inbox-row", drawn[3] ?? "");
    await expect.poll(async () => dismissedThreads()).toBe(3);
    expect(await inboxThreads()).toBe(1);
    expect(distinctKeys(posted)).toEqual([expect.any(String)]);
  } finally {
    await alice.close();
  }
});

test("Select all dismisses every row of the group in one request that names each of them, and Done pages them", async ({
  browser,
}) => {
  const THREADS = INBOX_DISMISSED_PAGE + 50;
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(issue.key, { priority: 2 });
  await seedBulkReplyThreads({ count: THREADS, issueKey: issue.key, prefix: "Mirror" });
  expect(await unreadThreadRows()).toBe(THREADS);

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const posted = watchDismisses(page);
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(GROUP_PAGE);
    expect(await bandHeadings(page)).toEqual([`P2 (${THREADS})`]);

    const drawn = await rows.evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
    );
    const checkbox = rows.first().getByRole("checkbox");
    await expect(checkbox).toHaveAttribute("aria-label", /^Select Mirror root \d+$/);
    await checkbox.check();
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("1 selected");
    await bar.getByRole("button", { name: "Select all" }).click();
    await expect(bar).toContainText("Every row selected");

    const seen = await seenReplies();
    const sent = nextDismiss(page);
    await bar.getByRole("button", { name: "Dismiss selected threads" }).click();
    const body = (await sent).postDataJSON() as {
      dismiss_through?: string;
      kind?: string[];
      seen_replies?: Record<string, InboxDismissSeen>;
      threads?: string[];
    };
    expect(Object.keys(body).sort()).toEqual(["seen_replies", "threads"]);
    const named = new Set(body.threads);
    expect(named.size).toBe(THREADS);
    expect([...named].every((id) => id.startsWith("reply:"))).toBe(true);
    for (const id of drawn) expect(named.has(id)).toBe(true);
    expect(body.seen_replies).toEqual(seen);

    await expect(rows).toHaveCount(0);
    await expect.poll(async () => dismissedThreads()).toBe(THREADS);
    expect(await inboxThreads()).toBe(0);
    expect(distinctKeys(posted)).toEqual([expect.any(String)]);

    const first = page.waitForResponse((response) => isDismissedPage(response));
    await pressDone(page, "done");
    await page.mouse.move(0, 0);
    await expect(page).toHaveURL(/[?&]show=done(&|$)/);
    const firstPage = (await (await first).json()) as MyRepliesResponse;
    expect(firstPage.next_cursor).toBeTruthy();
    await expect(rows.first()).toHaveAttribute("aria-setsize", String(INBOX_DISMISSED_PAGE));
    const more = page.locator('[data-inbox-show-more="done"]');
    await expect(more).toHaveText("Show more");
    await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
    await expect(more).toBeFocused();
    const next = page.waitForResponse((response) =>
      isDismissedPage(response, firstPage.next_cursor ?? undefined)
    );
    await page.keyboard.press("Enter");
    await next;
    await expect(rows.first()).toHaveAttribute("aria-setsize", String(THREADS));
    await expect(more).toHaveCount(0);

    const box = inboxList(page);
    const firstId = (await rows.first().getAttribute("data-inbox-row")) ?? "";
    const firstRow = row(page, firstId);
    await firstRow.getByRole("checkbox").check();
    await page.mouse.move(0, 0);
    await expect(bar).toContainText("1 selected");
    await box.evaluate((scroller) => {
      scroller.scrollTop = scroller.scrollHeight / 3;
    });
    await expect(firstRow).toHaveCount(0);
    await expect(bar).toContainText("1 selected");

    const secondId = (await rows.first().getAttribute("data-inbox-row")) ?? "";
    expect(secondId).not.toBe(firstId);
    await row(page, secondId).getByRole("checkbox").check();
    await expect(firstRow).toHaveCount(0);
    await expect(bar).toContainText("2 selected");
    const restoring = nextDismiss(page);
    await bar.getByRole("button", { name: "Move to Inbox selected threads" }).click();
    const restore = (await restoring).postDataJSON() as { restore: boolean; threads: string[] };
    expect(Object.keys(restore).sort()).toEqual(["restore", "threads"]);
    expect(restore.restore).toBe(true);
    expect([...restore.threads].sort()).toEqual([firstId, secondId].sort());
    await expect.poll(async () => dismissedThreads()).toBe(THREADS - 2);
    expect(await inboxThreads()).toBe(2);
    await pressDone(page, "inbox");
    await expect(firstRow).toBeVisible();
    await expect(row(page, secondId)).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("Select all under a search dismisses every matching row of a band wider than one page", async ({
  browser,
}) => {
  const MATCHING = GROUP_PAGE + 70;
  const OTHERS = 3;
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Rollout" });
  await patchIssue(issue.key, { priority: 2 });
  await seedBulkReplyThreads({ count: MATCHING, issueKey: issue.key, prefix: "Mirror" });
  await seedBulkReplyThreads({
    count: OTHERS,
    issueKey: issue.key,
    olderThan: 2 * MATCHING + 10,
    prefix: "Backup",
  });
  expect(await unreadThreadRows()).toBe(MATCHING + OTHERS);

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const posted = watchDismisses(page);
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(GROUP_PAGE);

    await page.getByRole("searchbox", { name: "Search asks" }).fill("mirror");
    await expect(page).toHaveURL(/q=mirror/);
    expect(await bandHeadings(page)).toEqual([`P2 (${MATCHING})`]);
    await expect(rows).toHaveCount(GROUP_PAGE);

    const checkbox = rows.first().getByRole("checkbox");
    await checkbox.check();
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("1 selected");
    await bar.getByRole("button", { name: "Select all" }).click();
    await expect(bar).toContainText("Every row selected");

    const seen = await seenReplies();
    const sent = nextDismiss(page);
    await bar.getByRole("button", { name: "Dismiss selected threads" }).click();
    const body = (await sent).postDataJSON() as {
      dismiss_through?: string;
      seen_replies?: Record<string, InboxDismissSeen>;
      threads?: string[];
    };
    expect(Object.keys(body).sort()).toEqual(["seen_replies", "threads"]);
    expect(new Set(body.threads).size).toBe(MATCHING);
    expect(new Set(Object.keys(body.seen_replies ?? {}))).toEqual(new Set(body.threads));
    for (const [id, drawn] of Object.entries(body.seen_replies ?? {})) {
      expect(drawn).toEqual(seen[id]);
    }

    await expect(rows).toHaveCount(0);
    await expect.poll(async () => dismissedThreads()).toBe(MATCHING);
    expect(await inboxThreads()).toBe(OTHERS);
    expect(distinctKeys(posted)).toEqual([expect.any(String)]);

    await page.getByRole("searchbox", { name: "Search asks" }).fill("");
    await expect(rows).toHaveCount(OTHERS);
  } finally {
    await alice.close();
  }
});

test("Done lists the dismissed threads, survives a reload, and Move to Inbox brings each back", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const rows = page.locator("[data-inbox-row]");
    const replyId = replyRowId(seeded.reply);
    const agentId = agentRowId(seeded.agent);
    await expect(rows).toHaveCount(3);

    for (const id of [replyId, agentId]) {
      await page.locator(`[data-inbox-dismiss="${id}"]`).first().click();
      await page.mouse.move(0, 0);
      await expect(page.locator(`[data-inbox-row="${id}"]`)).toHaveCount(0);
    }
    await expect(rows).toHaveCount(1);
    await expect.poll(async () => dismissedThreads()).toBe(2);

    await pressDone(page, "done");
    await page.mouse.move(0, 0);
    await expect(page).toHaveURL(/[?&]show=done(&|$)/);
    await expect(rows).toHaveCount(2);
    await expect(page.locator(`[data-inbox-row="${replyId}"]`)).toBeVisible();
    await expect(page.locator(`[data-inbox-row="${agentId}"]`)).toBeVisible();
    expect(await bandHeadings(page)).toEqual([]);
    await expect(controlRow(page).getByRole("button", { exact: true, name: "More" })).toHaveCount(
      0
    );

    await page.reload();
    await expect(rows).toHaveCount(2);
    await expect(page.locator(`[data-inbox-row="${replyId}"]`)).toBeVisible();

    await selectRow(page, replyId);
    const back = page.locator(`[data-inbox-dismiss="${replyId}"]`).first();
    await expect(back).toHaveText("Move to Inbox");
    await expect(back).toHaveAttribute("aria-label", `Move to Inbox: ${REPLY_SUBJECT}`);
    await back.click();
    await page.mouse.move(0, 0);
    await expect(page.locator(`[data-inbox-row="${replyId}"]`)).toHaveCount(0);
    await page.locator(`[data-inbox-dismiss="${agentId}"]`).first().click();
    await expect(rows).toHaveCount(0);
    await expect.poll(async () => dismissedThreads()).toBe(0);

    await pressDone(page, "inbox");
    await expect(page).not.toHaveURL(/[?&]show=/);
    await expect(rows).toHaveCount(3);
    await expect(page.locator("[data-inbox-row] [aria-label='Unread']")).toHaveCount(0);
    expect(await inboxThreads()).toBe(2);
  } finally {
    await alice.close();
  }
});

test("a reply somebody else writes brings a dismissed thread back into the Inbox, unread", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const rows = page.locator("[data-inbox-row]");
    const replyId = replyRowId(seeded.reply);
    const replyRow = page.locator(`[data-inbox-row="${replyId}"]`);
    await expect(rows).toHaveCount(3);

    await page.locator(`[data-inbox-dismiss="${replyId}"]`).first().click();
    await expect(replyRow).toHaveCount(0);
    await expect.poll(async () => dismissedThreads()).toBe(1);
    await expectSidebarInboxCount(page, 2);

    await createComment(
      seeded.issueKey,
      { body: "Make that two hours, from tonight.", reply_to: seeded.reply },
      asSession()
    );
    await expect(replyRow).toBeVisible();
    await expect(replyRow.locator("[aria-label='Unread']")).toHaveCount(1);
    await expect(rows).toHaveCount(3);
    await expectSidebarInboxCount(page, 3);
    await expect.poll(async () => dismissedThreads()).toBe(0);
  } finally {
    await alice.close();
  }
});

test("a reply the reader sends from Done leaves the thread there", async ({ browser }) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const rows = page.locator("[data-inbox-row]");
    const replyId = replyRowId(seeded.reply);
    await expect(rows).toHaveCount(3);
    await page.locator(`[data-inbox-dismiss="${replyId}"]`).first().click();
    await page.mouse.move(0, 0);
    await expect(page.locator(`[data-inbox-row="${replyId}"]`)).toHaveCount(0);
    await expect.poll(async () => dismissedThreads()).toBe(1);

    await pressDone(page, "done");
    await page.mouse.move(0, 0);
    await expect(rows).toHaveCount(1);
    await selectRow(page, replyId);
    const pane = inboxPane(page);
    await expect(pane.getByText("One hour, then it gives up.", { exact: true })).toBeVisible();
    const box = pane.getByRole("textbox", { name: "Reply" });
    await box.fill("Then we widen the window.");
    await expect(box).toHaveValue("Then we widen the window.");
    await pane.getByRole("button", { name: "Send" }).click();
    await expect(pane.getByText("Then we widen the window.", { exact: true })).toBeVisible();

    await expect(rows).toHaveCount(1);
    await expect(page.locator(`[data-inbox-row="${replyId}"]`)).toBeVisible();
    await expect.poll(async () => dismissedThreads()).toBe(1);
    expect(await inboxThreads()).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three seeded rows, with one marked while a Dismiss of another is refused.
test("on a phone a refused Dismiss is visible below the selection bar @phone @phone-only", async ({
  browser,
}) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    await page
      .locator(`[data-inbox-row="${agentRowId(seeded.agent)}"]`)
      .getByRole("checkbox")
      .check();
    await selectRow(page, replyRowId(seeded.reply));
    await page.mouse.move(0, 0);
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("1 selected");
    const refuse = await refusePosts(page, DISMISS_ROUTE);
    await paneScroller(page).focus();
    const sent = nextDismiss(page);
    await page.keyboard.press("e");
    expect((await sent).postDataJSON()).toMatchObject({ threads: [replyRowId(seeded.reply)] });
    refuse();

    const alert = page.getByRole("alert").filter({ hasText: "Could not dismiss 1 thread" });
    await expect(alert).toHaveText(`Could not dismiss 1 thread: ${WRITE_REFUSED.error}.`);
    await expect(alert).toBeVisible();
    await expect(readingView(page)).toBeVisible();
    await expect
      .poll(
        async () => {
          const [barBox, alertBox] = await Promise.all([bar.boundingBox(), alert.boundingBox()]);
          return (
            (alertBox?.y ?? Number.NEGATIVE_INFINITY) - (barBox?.y ?? 0) - (barBox?.height ?? 0)
          );
        },
        { message: "the refusal starts below the selection bar" }
      )
      .toBeGreaterThanOrEqual(0);
  } finally {
    await alice.close();
  }
});

test("a refused dismiss puts the row back where it stood and says so", async ({ browser }) => {
  const seeded = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice);
    const rows = page.locator("[data-inbox-row]");
    const replyId = replyRowId(seeded.reply);
    const replyRow = page.locator(`[data-inbox-row="${replyId}"]`);
    await expect(rows).toHaveCount(3);
    const before = await rows.evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
    );

    const refuse = await refusePosts(page, DISMISS_ROUTE);
    await selectRow(page, replyId);
    await page.locator(`[data-inbox-dismiss="${replyId}"]`).first().click();
    await expect(replyRow).toHaveCount(0);
    refuse();

    const alert = page.locator("[data-inbox-dismiss-refused]");
    await expect(alert).toHaveRole("alert");
    await expect(alert).toHaveText(`Could not dismiss 1 thread: ${WRITE_REFUSED.error}.`);
    await expect(replyRow).toBeVisible();
    expect(
      await rows.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row")))
    ).toEqual(before);
    await expectSidebarInboxCount(page, 3);
    expect(await dismissedThreads()).toBe(0);
  } finally {
    await alice.close();
  }
});
