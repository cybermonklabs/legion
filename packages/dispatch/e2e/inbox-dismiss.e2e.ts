/** @stack real dismiss and restore writes, bulk requests, refusals and reloads */
import { INBOX_DISMISSED_PAGE, inboxThreadRow } from "@legion/contracts";
import type { MyRepliesResponse } from "../web/src/api/types";
import { GROUP_PAGE } from "../web/src/features/inbox/InboxGroups";

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  deleteComment,
  deleteProjectAccessPerson,
  listMyReplies,
  patchIssue,
  putProjectAccessPerson,
} from "./api";
import { isDismissedPage } from "./dismissed-seed";
import { row } from "./dismissed-view";
import { controlRow } from "./filters";
import { pressDone, typeFilterCount } from "./inbox-filter";
import {
  inboxList,
  inboxPane,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import {
  agentRowId,
  asSession,
  COMPACT_VIEWPORT_WIDTH,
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
import { dismissedRows, dismisses, MARKS_ROUTE, writtenIds } from "./mark-requests";
import { sql } from "./psql";
import { refusePosts, WRITE_REFUSED } from "./sends";
import { type BrowserContext, expect, type Page, type Request, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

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
  return watchWrites(page, "PATCH", dismisses);
}

function nextDismiss(page: Page): Promise<Request> {
  return page.waitForRequest(dismisses);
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

async function seenReplies(): Promise<Record<string, Record<string, unknown>>> {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  return Object.fromEntries(
    (rows ?? [])
      .map(inboxThreadRow)
      .map((row) => [
        row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id),
        row.kind === "agent"
          ? { dismissed: true, newest_reply: row.reply.id, unread_replies: row.unread_reply_ids }
          : { dismissed: true, version: row.version },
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
    expect(dismissedRows(await sent)).toEqual({
      [replyRowId(seeded.reply)]: seen[replyRowId(seeded.reply)],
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
    expect(Object.keys(dismissedRows(await sent))).toEqual([agentRowId(seeded.agent)]);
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
    expect(dismissedRows(await sent)).toEqual(
      Object.fromEntries(picked.map((id) => [id, seen[id]]))
    );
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

test("a bulk Dismiss puts every thread away when another person deletes one and takes one out of the reader's sight before it arrives, and Done brings back what was put away", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other", default_assignee: "alice" });
  const reader = "bob@example.com";
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const closed = await createIssue({ project: "OTHER", title: "Lease handover" });
  const threadOn = async (key: string, question: string, author = reader) => {
    const root = await createComment(key, { body: question }, { login: author });
    if (author !== reader) {
      await createComment(key, { body: "I ask this too.", reply_to: root.id }, { login: reader });
    }
    await createComment(key, { body: `About: ${question}`, reply_to: root.id }, asSession());
    return root.id;
  };
  const kept = [
    await threadOn(issue.key, "How far back does a replay go?"),
    await threadOn(issue.key, "What stops a replay early?"),
  ];
  const deleted = await threadOn(issue.key, "Who widens the replay window?", "alice");
  const hidden = await threadOn(closed.key, "Who holds the lease?");
  await sql("update projects set visibility = 'private' where key = 'OTHER'");
  await putProjectAccessPerson("OTHER", reader);

  const bob = await asUser(browser, reader);
  try {
    const page = await inboxPage(bob);
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(4);
    const pickEveryRow = async () => {
      const count = await rows.count();
      await selectRow(page, (await rows.first().getAttribute("data-inbox-row")) ?? "");
      await page.mouse.move(0, 0);
      await selectedRow(page).focus();
      for (let index = 0; index < count; index += 1) {
        if (index > 0) await page.keyboard.press("j");
        await page.keyboard.press("x");
      }
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await expect(bar).toContainText(`${count} selected`);
      return bar;
    };

    const posted: string[][] = [];
    let between: Promise<unknown> | undefined;
    await page.route(MARKS_ROUTE, async (route) => {
      if (!dismisses(route.request())) return route.fallback();
      posted.push(writtenIds(route.request()).sort());
      between ??= deleteComment(deleted, { login: "alice" }).then(() => deleteProjectAccessPerson("OTHER", reader));
      await between;
      return route.fallback();
    });
    const bar = await pickEveryRow();
    await bar.getByRole("button", { name: "Dismiss selected threads" }).click();
    await expect(rows).toHaveCount(0);
    const all = [...kept, deleted, hidden].sort();
    await expect.poll(() => posted.length).toBe(1 + all.length);
    expect(posted[0]).toEqual(all);
    expect(posted.slice(1).flat().sort()).toEqual(all);
    await expect(page.getByRole("alert")).toHaveCount(0);
    await page.reload();
    await expect(inboxList(page)).toBeVisible();
    await expect(rows).toHaveCount(0);

    await pressDone(page, "done");
    await expect(rows).toHaveCount(3);
    posted.length = 0;
    const doneBar = await pickEveryRow();
    await doneBar.getByRole("button", { name: "Move to Inbox selected threads" }).click();
    await expect(rows).toHaveCount(0);
    expect(posted).toEqual([[...kept, deleted].sort()]);
    await pressDone(page, "inbox");
    await expect(rows).toHaveCount(3);
  } finally {
    await bob.close();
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
    const request = await sent;
    expect(Object.keys(request.postDataJSON())).toEqual(["items"]);
    const named = dismissedRows(request);
    expect(Object.keys(named)).toHaveLength(THREADS);
    expect(Object.keys(named).every((id) => id.startsWith("reply:"))).toBe(true);
    for (const id of drawn) expect(named).toHaveProperty([id]);
    expect(named).toEqual(seen);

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
    const request = await sent;
    expect(Object.keys(request.postDataJSON())).toEqual(["items"]);
    const named = dismissedRows(request);
    expect(Object.keys(named)).toHaveLength(MATCHING);
    for (const [id, drawn] of Object.entries(named)) expect(drawn).toEqual(seen[id]);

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
    const refuse = await refusePosts(page, MARKS_ROUTE, WRITE_REFUSED, dismisses);
    await paneScroller(page).focus();
    const sent = nextDismiss(page);
    await page.keyboard.press("e");
    expect(Object.keys(dismissedRows(await sent))).toEqual([replyRowId(seeded.reply)]);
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

    const refuse = await refusePosts(page, MARKS_ROUTE, WRITE_REFUSED, dismisses);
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
