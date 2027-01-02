/** @stack real mark-all is a server write, including its refusal */
import { GROUP_PAGE } from "../web/src/features/inbox/InboxGroups";

import { agentRow, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getAgentStates, listMyReplies } from "./api";
import { controlRow } from "./filters";
import { typeFilterCount } from "./inbox-filter";
import { selectedRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  compactInboxLink,
  expectInboxCount,
  expectSidebarInboxCount,
  holdReadMarks,
  replyRowId,
  seedAcceptedSend,
  seedAgentThread,
  seedBulkAgentThreads,
  seedBulkReplyThreads,
  seedCommentThread,
  THREAD_SESSION,
  unreadThreadRows,
} from "./inbox-threads";
import { MARKS_ROUTE, marksAllRead } from "./mark-requests";
import { holdPosts, refusePosts, WRITE_REFUSED } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const REPLY_THREADS = 600;
const AGENT_THREADS = 21;
const ASKS = 2;

interface Seeded {
  readonly issueKey: string;
  readonly accepted: string;
}

async function seedMany(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  for (const title of ["Ledger rollout", "Mirror retries"]) {
    const issue = await createIssue({ project: "CORE", title });
    await createAsk(issue.key, { question: `${title}: ship tonight?` }, asSession());
  }
  const threads = await createIssue({ project: "CORE", title: "Replay budget" });
  await seedBulkReplyThreads({ count: REPLY_THREADS, issueKey: threads.key, prefix: "Replay" });
  await seedBulkAgentThreads({ count: AGENT_THREADS - 1, prefix: "Rollout" });
  const accepted = await seedAcceptedSend({
    body: "Steer: take this as your own turn.",
    reply: "Took it, and here is the answer.",
  });
  expect(await unreadThreadRows()).toBe(REPLY_THREADS);
  expect((await listMyReplies({ kind: ["reply", "agent"], limit: 1 })).total).toBe(
    REPLY_THREADS + AGENT_THREADS
  );
  expect((await getAgentStates())[THREAD_SESSION.session_id]?.unread_replies).toBe(AGENT_THREADS);
  return { accepted, issueKey: threads.key };
}

function moreOf(within: Locator | Page): Locator {
  return controlRow(within).getByRole("button", { exact: true, name: "More" });
}

function markAllItem(page: Page): Locator {
  return page
    .getByRole("menu", { name: "More" })
    .getByRole("menuitem", { exact: true, name: "Mark all read" });
}

async function pressMarkAll(page: Page, within: Locator | Page = page): Promise<void> {
  await moreOf(within).click();
  await markAllItem(page).click();
}

// SLOW(>=2s): 621 unread threads written, five page loads that read their counts, and two replies
// that arrive live.
test("one click marks six hundred and twenty-one threads read, leaves every row in the list, and the counts stay down", async ({
  browser,
}) => {
  const seeded = await seedMany();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows.first()).toBeVisible();
    const unreadMarks = page.locator("[data-inbox-row] [aria-label='Unread']");
    await expectSidebarInboxCount(page, ASKS + REPLY_THREADS + AGENT_THREADS);
    const threadRows = page.locator('[data-inbox-row^="reply:"], [data-inbox-row^="agent:"]');
    await expect(rows).toHaveCount(GROUP_PAGE);
    await expect(threadRows).toHaveCount(GROUP_PAGE - ASKS);
    await expect(unreadMarks).toHaveCount(GROUP_PAGE - ASKS);
    const accepted = page.locator(`[data-inbox-row="${agentRowId(seeded.accepted)}"]`);
    await expect(accepted).toHaveCount(1);
    await expect(accepted.locator("[aria-label='Unread']")).toHaveCount(1);

    const held = await holdPosts(page, MARKS_ROUTE, marksAllRead);
    await pressMarkAll(page);
    await expect(moreOf(page)).toHaveCount(0);
    await expect(unreadMarks).toHaveCount(0);
    await expect(accepted.locator("[aria-label='Unread']")).toHaveCount(0);
    await expect(rows).toHaveCount(GROUP_PAGE);
    expect(await typeFilterCount(page, "Threads")).toBe(REPLY_THREADS + AGENT_THREADS);
    await expectSidebarInboxCount(page, ASKS);

    held.release();
    await held.settled();
    await expect.poll(async () => unreadThreadRows()).toBe(0);
    await expect
      .poll(async () => {
        const state = (await getAgentStates())[THREAD_SESSION.session_id];
        return state === undefined ? 0 : state.unread_replies;
      })
      .toBe(0);
    await page.unrouteAll();
    await page.reload();
    await expect(rows).toHaveCount(GROUP_PAGE);
    await expect(unreadMarks).toHaveCount(0);
    await expectSidebarInboxCount(page, ASKS);
    expect(await typeFilterCount(page, "Threads")).toBe(REPLY_THREADS + AGENT_THREADS);

    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto("/agents");
    await expect(page.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();
    await expect(compactInboxLink(page)).toHaveText(`Inbox ${ASKS}`);
    await page.setViewportSize({ height: 720, width: 1280 });

    await page.goto("/agents");
    await expect(page.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();
    await expect(agentRow(page, THREAD_SESSION.session_id)).toHaveCount(1);
    await expect(page.getByRole("button", { name: /^New repl/ })).toHaveCount(0);

    await page.goto("/");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", agentRowId(seeded.accepted));
    await expect(moreOf(page)).toHaveCount(0);
    const late = await seedCommentThread(
      seeded.issueKey,
      "One more question about the replay.",
      "One more answer about the replay."
    );
    await seedAgentThread({ body: "And the rollout?", replies: ["Still green."] });
    await expect(page.locator(`[data-inbox-row="${replyRowId(late)}"]`)).toBeVisible();
    await expect(unreadMarks).toHaveCount(2);
    await pressMarkAll(page);
    await expect(unreadMarks).toHaveCount(0);
    await expect.poll(async () => unreadThreadRows()).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 621 unread threads written, and a phone page and its drawer that read them.
test("the drawer's Mark all read clears the same counts and keeps its rows @phone", async ({
  browser,
}) => {
  await seedMany();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    await expect(page.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();
    await expectInboxCount(page, ASKS + REPLY_THREADS + AGENT_THREADS);
    await page.locator("body").focus();
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    await expect(drawer).toBeVisible();
    await expect(drawer.locator("[data-inbox-row]").first()).toBeVisible();
    await expect(drawer.locator("[data-inbox-row]")).toHaveCount(GROUP_PAGE);

    const held = await holdPosts(page, MARKS_ROUTE, marksAllRead);
    await pressMarkAll(page, drawer);
    await moreOf(drawer).click();
    await expect(page.getByRole("menu", { name: "More" })).toBeVisible();
    await expect(markAllItem(page)).toHaveCount(0);
    await moreOf(drawer).click();
    await expect(drawer.locator("[data-inbox-row] [aria-label='Unread']")).toHaveCount(0);
    expect(await typeFilterCount(page, "Threads", drawer)).toBe(REPLY_THREADS + AGENT_THREADS);
    await expectInboxCount(page, ASKS, true);
    await expect(drawer.locator("[data-inbox-row]")).toHaveCount(GROUP_PAGE);

    held.release();
    await held.settled();
    await expect.poll(async () => unreadThreadRows()).toBe(0);
    await expectInboxCount(page, ASKS, true);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 621 unread threads written, and a page that reads them before and after the refusal.
test("a refused Mark all read brings the marks and the counts back and says nothing was marked", async ({
  browser,
}) => {
  await seedMany();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows.first()).toBeVisible();
    await expect(page.locator('[data-inbox-row^="reply:"]').first()).toBeVisible();
    await expect(page.locator('[data-inbox-row^="agent:"]').first()).toBeVisible();
    await expectSidebarInboxCount(page, ASKS + REPLY_THREADS + AGENT_THREADS);
    const before = await rows.count();
    expect(before).toBeGreaterThan(ASKS);

    const unreadBefore = await page.locator("[data-inbox-row] [aria-label='Unread']").count();
    expect(unreadBefore).toBeGreaterThan(0);

    const refuse = await refusePosts(page, MARKS_ROUTE, WRITE_REFUSED, marksAllRead);
    const unreadMarks = page.locator("[data-inbox-row] [aria-label='Unread']");
    await pressMarkAll(page);
    await expect(unreadMarks).toHaveCount(0);
    await expect(rows).toHaveCount(before);
    await expectSidebarInboxCount(page, ASKS);
    refuse();

    const alert = page.locator("[data-inbox-mark-all-refused]");
    await expect(alert).toHaveRole("alert");
    await expect(alert).toHaveText("Nothing was marked read.");
    await expect(unreadMarks).toHaveCount(unreadBefore);
    await expect(rows).toHaveCount(before);
    await expectSidebarInboxCount(page, ASKS + REPLY_THREADS + AGENT_THREADS);
    expect(await unreadThreadRows()).toBe(REPLY_THREADS);
  } finally {
    await alice.close();
  }
});
