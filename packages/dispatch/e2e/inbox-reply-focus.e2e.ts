/** @stack real the server commits a held Reply, takes a dismissal from another tab, and the page
 *  reads its Inbox back live */
import { inboxThreadRow } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, dismissInbox, listComments, listMyReplies } from "./api";
import { row } from "./dismissed-view";
import { holdFirstRequest } from "./editor";
import { frameAndTask, tabWalk } from "./focus";
import { expectStillOnBody, scrollOffsets } from "./frames";
import {
  inboxList,
  inboxPane,
  paneScroller,
  readingView,
  readingViewOf,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { type APIResponse, expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const REPLY = "Then I take it from six.";
const PAGER = "Who holds the pager?";
const RUNBOOK = "Is the runbook current?";
/** An agent session id of the right form that no read of the page has answered: a draft that
 *  names it makes Send read the session's state before it posts, where a known one posts at once. */
const UNSEEN_SESSION = "01a0e0c1-0000-7000-8000-00000000f00d";

async function selectWithKeys(page: Page, id: string): Promise<void> {
  await expect(selectedRow(page)).toHaveCount(1);
  const ids = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((drawn) => drawn.getAttribute("data-inbox-row")));
  // The selection is settled on one row, and no write or live event changes the seeded Inbox
  // before these keys, so this read is the row their moves start from.
  const from = ids.indexOf(await selectedRow(page).getAttribute("data-inbox-row"));
  const to = ids.indexOf(id);
  expect(from).toBeGreaterThanOrEqual(0);
  expect(to, `${id} among the rows ${ids.join(", ")}`).toBeGreaterThanOrEqual(0);
  for (let at = from; at !== to; at += to > from ? 1 : -1) {
    await page.keyboard.press(to > from ? "j" : "k");
  }
  await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
}

async function dismissElsewhere(thread: string): Promise<void> {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  const listed = (rows ?? []).map(inboxThreadRow).find((entry) => entry.thread_id === thread);
  if (listed === undefined || listed.kind === "agent") {
    throw new Error(`alice's Inbox does not list the comment thread ${thread}`);
  }
  await dismissInbox({
    seen_replies: { [replyRowId(thread)]: { version: listed.version } },
    threads: [replyRowId(thread)],
  });
}

/** Resolves once a read of the Inbox's rows that the page asked for after `after` resolved has
 *  answered, so a live read made while the Reply's response was held does not count. */
async function inboxReadAfter(page: Page, after: Promise<unknown>): Promise<void> {
  let answered = false;
  void after.then(() => {
    answered = true;
  });
  const request = await page.waitForRequest((request) => {
    const url = new URL(request.url());
    return (
      answered &&
      request.method() === "GET" &&
      url.pathname === "/api/v1/me/replies" &&
      url.searchParams.get("state") === "inbox"
    );
  });
  const response = await request.response();
  expect(response?.ok(), "the page read its Inbox back after the Reply's response").toBe(true);
  await response?.finished();
}

/** Opens alice's Inbox at 1440 px with the comment threads `listed` as its rows, and steps into
 *  the reading column of `thread` by keys alone. */
async function openColumnOf(page: Page, listed: readonly string[], thread: string): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(listed.length);
  for (const id of listed) await expect(row(page, replyRowId(id))).toBeVisible();
  // The pointer leaves the list, so it holds no row under it, and the keymap takes the keys from
  // the body.
  await page.mouse.move(0, 0);
  await page.locator("body").focus();
  await selectWithKeys(page, replyRowId(thread));
  await page.keyboard.press("l");
  await expect(paneScroller(page)).toBeFocused();
}

/** Presses Enter on the focused Send of a Reply and holds the page's POST to `commentsPath` once
 *  the server has committed it: the route that answers the page, and the committed response. */
async function sendHeldReply(
  page: Page,
  commentsPath: string
): Promise<{ committed: APIResponse; held: Route }> {
  const post = await holdFirstRequest(page, new RegExp(`${commentsPath}$`), { method: "POST" });
  await page.keyboard.press("Enter");
  const held = await post.held;
  return { committed: await held.fetch(), held };
}

/** Reads that the server committed the Reply whose response is held and that its held Send keeps
 *  the focus: the window the row's dismissal is to fall in. */
async function expectReplyHeld(send: Locator, committed: APIResponse): Promise<void> {
  expect(committed.ok(), "the server committed the Reply whose response is held").toBe(true);
  await expect(send).toHaveText("Sending…");
  await expect(send).toHaveAttribute("aria-disabled", "true");
  await expect(send).not.toHaveAttribute("disabled");
  await expect(send).toBeFocused();
}

/** Lets the reader's Reply on `thread` answer through `release`, and resolves once its answer and
 *  the Inbox read after it have landed and the server keeps the Reply. */
async function landReply(
  page: Page,
  issueKey: string,
  thread: string,
  release: () => Promise<void> | void
): Promise<void> {
  const commentsPath = `/api/v1/issues/${issueKey}/comments`;
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" && new URL(response.url()).pathname === commentsPath
  );
  const readBack = inboxReadAfter(page, answered);
  await release();
  expect((await answered).ok(), "the server answered the reader's Reply").toBe(true);
  await readBack;
  expect(await listComments(issueKey), "the server keeps the reader's Reply").toContainEqual(
    expect.objectContaining({ body: expect.stringContaining(REPLY), reply_to: thread })
  );
}

const cases = [
  {
    dismissWhilePending: true,
    title:
      "another tab dismissing a thread while its Inbox Reply is pending leaves the focus on the body and scrolls nothing once the Reply lands @webkit",
  },
  {
    dismissWhilePending: false,
    title:
      "an Inbox Reply keeps its Send focused through its read-back, and another tab's dismissal after it leaves the focus on the body and scrolls nothing @webkit",
  },
] as const;

for (const { dismissWhilePending, title } of cases) {
  // @webkit: the column's switch takes the focused Send away, the focus fixup WebKit makes with
  // no `focusout` (e2e/README.md, `webkit`).
  // SLOW(>=2s): seed two threads, commit a Reply whose response is held, then dismiss elsewhere.
  test(title, async ({ browser }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
    const thread = await seedCommentThread(issue.key, PAGER, "I do, until six.");
    const next = await seedCommentThread(issue.key, RUNBOOK, "It was checked last week.");
    const commentsPath = `/api/v1/issues/${issue.key}/comments`;
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto("/");
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(2);
      await expect(row(page, replyRowId(thread))).toBeVisible();
      await expect(row(page, replyRowId(next))).toBeVisible();
      // The pointer leaves the list, so it holds no row under it, and the keymap takes the keys
      // from the body.
      await page.mouse.move(0, 0);
      await page.locator("body").focus();
      await selectWithKeys(page, replyRowId(thread));
      await page.keyboard.press("l");
      await expect(paneScroller(page)).toBeFocused();
      const pane = inboxPane(page);
      const box = pane.getByRole("textbox", { name: "Reply" });
      const tab = tabWalk(page, 40);
      await tab(box, "Tab reaches the reply box");
      await page.keyboard.type(REPLY);
      const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
      await tab(send, "Tab reaches the reply box's Send");
      const post = await holdFirstRequest(page, new RegExp(`${commentsPath}$`), {
        method: "POST",
      });
      await page.keyboard.press("Enter");
      const held = await post.held;
      const committed = await held.fetch();
      let released = false;
      try {
        expect(committed.ok(), "the server committed the Reply whose response is held").toBe(true);
        await expect(send).toHaveText("Sending…");
        await expect(send).toHaveAttribute("aria-disabled", "true");
        await expect(send).not.toHaveAttribute("disabled");
        await expect(send).toBeFocused();

        const releaseReply = async () => {
          const answered = page.waitForResponse(
            (response) =>
              response.request().method() === "POST" &&
              new URL(response.url()).pathname === commentsPath
          );
          const readBack = inboxReadAfter(page, answered);
          released = true;
          await held.fulfill({ response: committed });
          expect((await answered).ok()).toBe(true);
          await readBack;
          expect(
            await listComments(issue.key),
            "the server keeps the reader's Reply"
          ).toContainEqual(expect.objectContaining({ body: REPLY, reply_to: thread }));
        };

        if (!dismissWhilePending) {
          await releaseReply();
          await frameAndTask(page);
          await expect(row(page, replyRowId(thread))).toHaveAttribute(
            "data-inbox-selected",
            "true"
          );
          await expect(pane).toContainText(PAGER);
          await expect(box).toHaveValue("");
          await expect(send).toHaveText("Send");
          await expect(send).toBeFocused();
        }

        const focused = await send.evaluateHandle((node) => node);
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await dismissElsewhere(thread);
        await expect(row(page, replyRowId(thread))).toHaveCount(0);
        if (dismissWhilePending) {
          await frameAndTask(page);
          await expect(pane).toContainText(PAGER);
          await expect(send).toHaveText("Sending…");
          await expect(send).toHaveAttribute("aria-disabled", "true");
          expect(
            await focused.evaluate((node) => node === document.activeElement),
            "the retained composer's held Send keeps the focus after the live removal"
          ).toBe(true);
          expect(await offsets(), "nothing scrolled as the row left").toEqual(before);
          await releaseReply();
        }

        await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", replyRowId(next));
        await expect(pane).toContainText(RUNBOOK);
        await expect(pane).not.toContainText(PAGER);
        expect(
          await focused.evaluate((node) => node.isConnected),
          "the focused Send left the page, so the row reads a real loss"
        ).toBe(false);
        await expectStillOnBody(
          page,
          offsets,
          before,
          "another tab's dismissal took the Reply's thread and the column showed the next thread"
        );
      } finally {
        if (!released) await held.fulfill({ response: committed });
      }
    } finally {
      await alice.close();
    }
  });
}

// @webkit: the column's switch takes the focused Send away, the focus fixup WebKit makes with no
// `focusout` (e2e/README.md, `webkit`).
// SLOW(>=2s): seed two threads, hold the agent-state read a Send waits on, dismiss elsewhere, then
// let the Reply go out and land.
test("another tab dismissing a thread while its Inbox Reply waits on an agent's state read leaves the focus on the body and scrolls nothing, before and after the Reply lands @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const thread = await seedCommentThread(issue.key, PAGER, "I do, until six.");
  const next = await seedCommentThread(issue.key, RUNBOOK, "It was checked last week.");
  const commentsPath = `/api/v1/issues/${issue.key}/comments`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openColumnOf(page, [thread, next], thread);
    const pane = inboxPane(page);
    const statesHeld = Promise.withResolvers<void>();
    const namingReads: string[] = [];
    // Held from before the draft names the session, so the page has no answer for it when Send is
    // pressed, and the Send waits on this read before it posts.
    await page.route(
      (url) => url.pathname === "/api/v1/agents/states" || url.pathname === "/api/v1/agents",
      async (route) => {
        const url = new URL(route.request().url());
        if (url.searchParams.getAll("id").includes(UNSEEN_SESSION)) namingReads.push(url.href);
        await statesHeld.promise;
        await route.continue();
      }
    );
    let posted = 0;
    page.on("request", (request) => {
      if (request.method() === "POST" && new URL(request.url()).pathname === commentsPath) {
        posted += 1;
      }
    });
    try {
      await pane
        .getByRole("textbox", { name: "Reply" })
        .fill(`dispatch://agent/${UNSEEN_SESSION} ${REPLY}`);
      const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
      await send.focus();
      await page.keyboard.press("Enter");
      await expect
        .poll(() => namingReads.length, "an agent-state read naming the draft's session is held")
        .toBeGreaterThan(0);
      await expect(send).toHaveText("Sending…");
      await expect(send).toHaveAttribute("aria-disabled", "true");
      await expect(send).toBeFocused();
      expect(posted, "no Reply is posted while the agent-state read it waits on is held").toBe(0);

      const focused = await send.evaluateHandle((node) => node);
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      await dismissElsewhere(thread);
      await expect(row(page, replyRowId(thread))).toHaveCount(0);
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", replyRowId(next));
      await expect(pane).toContainText(RUNBOOK);
      await expect(pane).not.toContainText(PAGER);
      expect(
        await focused.evaluate((node) => node.isConnected),
        "the focused Send left the page, so the row reads a real loss"
      ).toBe(false);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another tab's dismissal took the thread whose Reply waited on an agent's state, and the column showed the next thread"
      );
      expect(posted, "the Reply still waited on the held agent-state read").toBe(0);

      await landReply(page, issue.key, thread, () => statesHeld.resolve());
      await expectStillOnBody(
        page,
        offsets,
        before,
        "the Reply went out once its agent-state read answered, and the Inbox read back after it"
      );
    } finally {
      statesHeld.resolve();
      await page.unrouteAll({ behavior: "wait" });
    }
  } finally {
    await alice.close();
  }
});

// @webkit: the column's going takes the focused Send away, the focus fixup WebKit makes with no
// `focusout` (e2e/README.md, `webkit`).
// SLOW(>=2s): seed a thread, commit a Reply whose response is held, then dismiss elsewhere.
test("another tab dismissing the Inbox's one thread while its Reply is pending leaves the focus on the body, not on the empty list, and scrolls nothing once the Reply lands @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const thread = await seedCommentThread(issue.key, PAGER, "I do, until six.");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openColumnOf(page, [thread], thread);
    const pane = inboxPane(page);
    const box = pane.getByRole("textbox", { name: "Reply" });
    const tab = tabWalk(page, 40);
    await tab(box, "Tab reaches the reply box");
    await page.keyboard.type(REPLY);
    const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await tab(send, "Tab reaches the reply box's Send");
    const { committed, held } = await sendHeldReply(page, `/api/v1/issues/${issue.key}/comments`);
    let released = false;
    try {
      await expectReplyHeld(send, committed);
      const focused = await send.evaluateHandle((node) => node);
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      await dismissElsewhere(thread);
      await expect(row(page, replyRowId(thread))).toHaveCount(0);
      released = true;
      await landReply(page, issue.key, thread, () => held.fulfill({ response: committed }));

      await expect(pane).toHaveCount(0);
      // The empty list is the stop a loss of the reader's own lands on (`focusEmptyList`).
      await expect(inboxList(page)).toBeVisible();
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(0);
      expect(
        await focused.evaluate((node) => node.isConnected),
        "the focused Send left the page, so the row reads a real loss"
      ).toBe(false);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another tab's dismissal took the Inbox's one thread, and its column went once the Reply landed"
      );
    } finally {
      if (!released) await held.fulfill({ response: committed });
    }
  } finally {
    await alice.close();
  }
});

// @webkit: the reading view's going takes the focused Send away, the focus fixup WebKit makes
// with no `focusout` (e2e/README.md, `webkit`).
// SLOW(>=2s): seed a thread, commit a Reply in the reading view whose response is held, then
// dismiss elsewhere.
test("below 1280 px another tab dismissing the Inbox's one thread open in the reading view while its Reply is pending leaves the focus on the body, not on the empty list, and scrolls nothing once the Reply lands @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const thread = await seedCommentThread(issue.key, PAGER, "I do, until six.");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto("/");
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(1);
    await selectRow(page, replyRowId(thread));
    // The click leaves the pointer where the row stood, which would hold a row under it drawn
    // when the list comes back in the view's place.
    await page.mouse.move(0, 0);
    const view = readingViewOf(page, replyRowId(thread));
    const pane = inboxPane(page);
    const box = pane.getByRole("textbox", { name: "Reply" });
    await box.fill(REPLY);
    const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await tabWalk(page, 40)(send, "Tab reaches the reply box's Send");
    const { committed, held } = await sendHeldReply(page, `/api/v1/issues/${issue.key}/comments`);
    let released = false;
    try {
      await expectReplyHeld(send, committed);
      const focused = await send.evaluateHandle((node) => node);
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      await dismissElsewhere(thread);
      await expect(row(page, replyRowId(thread))).toHaveCount(0);
      await frameAndTask(page);
      await expect(view).toBeVisible();
      await expect(send).toHaveText("Sending…");
      expect(
        await focused.evaluate((node) => node === document.activeElement),
        "the retained view's held Send keeps the focus after the live removal"
      ).toBe(true);
      expect(await offsets(), "nothing scrolled as the row left").toEqual(before);
      released = true;
      await landReply(page, issue.key, thread, () => held.fulfill({ response: committed }));

      await expect(readingView(page)).toHaveCount(0);
      // The empty list is the stop a loss of the reader's own lands on (`focusEmptyList`).
      await expect(inboxList(page)).toBeVisible();
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(0);
      expect(
        await focused.evaluate((node) => node.isConnected),
        "the focused Send left the page, so the row reads a real loss"
      ).toBe(false);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another tab's dismissal took the Inbox's one thread open in the reading view, and the view gave way to the empty list once the Reply landed"
      );
    } finally {
      if (!released) await held.fulfill({ response: committed });
    }
  } finally {
    await alice.close();
  }
});
