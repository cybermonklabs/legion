/** @stack real the server commits a held Reply, takes another tab's dismissal or another session's
 *  reopen, and the page reads its Inbox back live */
import { inboxThreadRow } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  dismissInbox,
  getAsk,
  listComments,
  listMyReplies,
  patchIssue,
} from "./api";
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
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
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

/** Opens alice's Inbox at 1440 px with the threads `listed` as its rows, and steps into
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

/** Reads that the server committed the Reply whose response is held and that its held button,
 *  saying `busy`, keeps the focus: the window the live change is to fall in. */
async function expectReplyHeld(
  send: Locator,
  committed: APIResponse,
  busy = "Sending…"
): Promise<void> {
  expect(committed.ok(), "the server committed the Reply whose response is held").toBe(true);
  await expect(send).toHaveText(busy);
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
test("another tab dismissing the Inbox's one thread open in the phone reading view while its Reply is pending leaves the focus on the body, not on the empty list, and scrolls nothing once the Reply lands @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const thread = await seedCommentThread(issue.key, PAGER, "I do, until six.");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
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

// @webkit: the column's switch takes the focused Send away, the focus fixup WebKit makes with no
// `focusout` (e2e/README.md, `webkit`).
// SLOW(>=2s): seed two threads, step from one to the other and pick it again, commit a Reply
// whose response is held, then dismiss elsewhere.
test("after a step to the next thread and a pick back, another tab dismissing a thread while its Inbox Reply is pending leaves the focus on the body and scrolls nothing once the Reply lands @webkit", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const thread = await seedCommentThread(issue.key, PAGER, "I do, until six.");
  const next = await seedCommentThread(issue.key, RUNBOOK, "It was checked last week.");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(2);
    await page.mouse.move(0, 0);
    await page.locator("body").focus();
    await selectWithKeys(page, replyRowId(thread));
    // The reader steps on to the other thread, then picks this one again with the pointer, which
    // is no step: the read that later hands the selection on to the other thread is not this step.
    await selectWithKeys(page, replyRowId(next));
    await selectRow(page, replyRowId(thread));
    await expect(row(page, replyRowId(thread))).toHaveAttribute("data-inbox-selected", "true");
    await page.mouse.move(0, 0);
    await page.locator("body").focus();
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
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

      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", replyRowId(next));
      await expect(pane).toContainText(RUNBOOK);
      expect(
        await focused.evaluate((node) => node.isConnected),
        "the focused Send left the page, so the row reads a real loss"
      ).toBe(false);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another tab's dismissal took the thread the reader had stepped away from and picked again, and the column showed the next thread"
      );
    } finally {
      if (!released) await held.fulfill({ response: committed });
    }
  } finally {
    await alice.close();
  }
});

// A Reply keeps its thread, so a Reply's form that goes while the Reply is out went for another
// reason, and its loss moves nothing (`own-send-landing.ts`'s `canLand`). The ask's issue is
// bob's, so the ask waits on him, and a close withdrew it: its thread is one of alice's Reply
// rows, and its record takes a reply (`AskThread`'s `takesReply`). Another session reopens the
// issue while alice's Reply under that record is out, which brings the ask back open, and an open
// ask takes no reply, so the Reply's form goes with its focused button. The thread stays listed:
// an open ask is left out of the Reply rows of the person it waits on alone (`myRepliesOwner`, the
// server's replies.go). The row runs in the reading column and in the phone reading view, whose
// own stop a landing there would take.
// @webkit: the ask's reopening takes the focused Reply away with its form, the focus fixup WebKit
// makes with no `focusout` (e2e/README.md, `webkit`).
// SLOW(>=2s): seed an ask's thread and close its issue, commit a Reply whose response is held, then
// reopen the issue elsewhere.
for (const layout of ["reading column", "phone reading view"] as const) {
  test(`another session reopening a withdrawn ask's issue while the reader's Inbox Reply on its thread in the ${layout} is pending takes the Reply's form with the thread still listed, and leaves the focus on the body and scrolls nothing @webkit`, async ({
    browser,
  }) => {
    const question = "Ship the canary today?";
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
    await patchIssue(issue.key, { assignee: "bob" });
    const ask = await createAsk(issue.key, { question }, asSession());
    expect(ask, "SETUP: the ask waits on bob").toMatchObject({
      asked_of: null,
      state: "open",
      waiting_on_person: "bob",
    });
    await createComment(issue.key, { ask_id: ask.id, body: "Only once the pager is handed over." });
    await createComment(issue.key, { ask_id: ask.id, body: "Noted: after six." }, asSession());
    await patchIssue(issue.key, { status: "done" }, asSession());
    expect((await getAsk(ask.id)).ask.state, "SETUP: the close withdrew the ask").toBe("resolved");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const opened = async () => {
        if (layout === "reading column") {
          await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", replyRowId(ask.id));
        } else {
          await expect(readingViewOf(page, replyRowId(ask.id))).toBeVisible();
        }
      };
      if (layout === "reading column") {
        await openColumnOf(page, [ask.id], ask.id);
      } else {
        await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
        await page.goto("/");
        await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(1);
        await selectRow(page, replyRowId(ask.id));
        // The click leaves the pointer where the row stood, which would hold a row under it drawn
        // when the list comes back in the view's place.
        await page.mouse.move(0, 0);
      }
      await opened();
      const card = inboxPane(page).locator(
        `[data-inbox-thread="${ask.id}"] [data-ask-card="${ask.id}"]`
      );
      const head = card.locator("[data-ask-card-head]");
      const resolvedState = head.locator('[data-ask-state="resolved"]');
      await expect(resolvedState, "SETUP: the selected ask is withdrawn").toHaveText("Withdrawn");
      const box = card.getByRole("textbox", { name: "Reply" });
      await box.fill(REPLY);
      const reply = card.getByRole("button", { name: /^(Reply|Replying…)$/ });
      await tabWalk(page, 40)(reply, "SETUP: Tab reaches the Reply under the ask's record");
      const { committed, held } = await sendHeldReply(page, `/api/v1/issues/${issue.key}/comments`);
      try {
        await expectReplyHeld(reply, committed, "Replying…");
        const focused = await reply.evaluateHandle((node) => node);
        const offsets = await scrollOffsets(page);
        const before = await offsets();

        await patchIssue(issue.key, { status: "backlog" }, asSession());
        expect(
          (await getAsk(ask.id)).ask.state,
          "SETUP: the reopen brought the ask back open"
        ).toBe("open");
        await expect(
          box,
          "SETUP: the reopened ask takes no reply, so its Reply form went"
        ).toHaveCount(0);
        await expect(head).toBeVisible();
        await expect(resolvedState).toHaveCount(0);
        await expect(card).toContainText(question);
        await opened();
        const { rows } = await listMyReplies({ kind: ["reply"], state: "inbox" });
        expect(
          (rows ?? []).map(inboxThreadRow).some((entry) => entry.thread_id === ask.id),
          "SETUP: Dispatch still lists the ask's thread among alice's Reply rows"
        ).toBe(true);
        expect(
          await focused.evaluate((node) => node.isConnected),
          "SETUP: the focused Reply left the page, so the row reads a real loss"
        ).toBe(false);
        await frameAndTask(page);
        await expectStillOnBody(
          page,
          offsets,
          before,
          "another session's reopening of the ask's issue took the Reply's form while the Reply was out"
        );
      } finally {
        await held.fulfill({ response: committed });
      }
    } finally {
      await alice.close();
    }
  });
}
