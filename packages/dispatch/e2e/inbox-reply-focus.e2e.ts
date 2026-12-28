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
import { type APIResponse, expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const REPLY = "Then I take it from six.";
let started = 0;
let noted: string[] = [];
function note(what: string): void {
  noted.push(`${Date.now() - started} ${what}`);
}
function watch(page: Page): void {
  started = Date.now();
  noted = [];
  const kept = (url: string) => {
    const at = new URL(url);
    return /\/me\/replies$|\/comments$/u.test(at.pathname) ? at.pathname + at.search : undefined;
  };
  page.on("request", (sent) => {
    const at = kept(sent.url());
    if (at !== undefined) note(`request ${sent.method()} ${at}`);
  });
  page.on("response", (sent) => {
    const at = kept(sent.url());
    if (at !== undefined) note(`response ${sent.status()} ${sent.request().method()} ${at}`);
  });
  page.on("requestfailed", (sent) => {
    const at = kept(sent.url());
    if (at !== undefined) note(`failed ${sent.method()} ${at} ${sent.failure()?.errorText}`);
  });
}
test.beforeEach(() => {
  test.skip(test.info().project.name !== "chromium", "scratch");
});
test.afterEach(() => {
  const info = test.info();
  console.log(`LOG1061 ${info.project.name} repeat ${info.repeatEachIndex} ${info.status}: ${noted.join(" | ")}`);
});
const PAGER = "Who holds the pager?";
const RUNBOOK = "Is the runbook current?";
const UNSEEN_SESSION = "01a0e0c1-0000-7000-8000-00000000f00d";

async function selectWithKeys(page: Page, id: string): Promise<void> {
  await expect(selectedRow(page)).toHaveCount(1);
  const ids = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((drawn) => drawn.getAttribute("data-inbox-row")));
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

async function inboxReadAfter(page: Page, after: Promise<unknown>): Promise<void> {
  let answered = false;
  void after.then(() => {
    answered = true;
    note("THE TEST NOTES THE ANSWER");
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
  note("the read back is over");
}

async function openColumnOf(page: Page, listed: readonly string[], thread: string): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(listed.length);
  for (const id of listed) await expect(row(page, replyRowId(id))).toBeVisible();
  await page.mouse.move(0, 0);
  await page.locator("body").focus();
  await selectWithKeys(page, replyRowId(thread));
  await page.keyboard.press("l");
  await expect(paneScroller(page)).toBeFocused();
  await expect(inboxPane(page).getByRole("textbox", { name: "Reply" })).toBeVisible();
}

async function sendHeldReply(
  page: Page,
  commentsPath: string
): Promise<{ committed: APIResponse; held: Route }> {
  const post = await holdFirstRequest(page, new RegExp(`${commentsPath}$`), { method: "POST" });
  await page.keyboard.press("Enter");
  const held = await post.held;
  return { committed: await held.fetch(), held };
}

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
  note("THE TEST RELEASES THE ANSWER");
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
      await openColumnOf(page, [thread, next], thread);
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

// SLOW(>=2s): seed two threads, hold the agent-state read a Send waits on, dismiss elsewhere, then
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

// SLOW(>=2s): seed a thread, commit a Reply in the reading view whose response is held, then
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
    watch(page);
    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto("/");
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(1);
    await selectRow(page, replyRowId(thread));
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
      note("another tab dismisses");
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

// SLOW(>=2s): seed two threads, step from one to the other and pick it again, commit a Reply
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
    await selectWithKeys(page, replyRowId(next));
    await selectRow(page, replyRowId(thread));
    await expect(row(page, replyRowId(thread))).toHaveAttribute("data-inbox-selected", "true");
    await page.mouse.move(0, 0);
    await page.locator("body").focus();
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const pane = inboxPane(page);
    const box = pane.getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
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

// SLOW(>=2s): seed an ask's thread and close its issue, commit a Reply whose response is held, then
for (const layout of ["reading column", "reading view below 1280 px"] as const) {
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
        await page.setViewportSize({ height: 900, width: 1024 });
        await page.goto("/");
        await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(1);
        await selectRow(page, replyRowId(ask.id));
        await page.mouse.move(0, 0);
      }
      await opened();
      const pane = inboxPane(page);
      await expect(
        pane.getByTestId("ask-resolution-badge"),
        "SETUP: the column shows the withdrawn ask's record"
      ).toHaveText("Withdrawn");
      const box = pane.getByRole("textbox", { name: "Reply" });
      await box.fill(REPLY);
      const reply = pane.getByRole("button", { name: /^(Reply|Replying…)$/ });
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
        await expect(pane.getByTestId("ask-resolution-badge")).toHaveCount(0);
        await expect(pane).toContainText(question);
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

test("PROBE a request pressed right after a hold is turned on", async ({ browser }) => {
  test.setTimeout(150_000);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await page.evaluate(() => {
      const kept = window as unknown as { probe: number; answered: number };
      kept.probe = -1;
      kept.answered = -1;
      const button = document.createElement("button");
      button.id = "probe";
      button.addEventListener("click", () => {
        const at = kept.probe;
        void fetch(`/api/v1/me/replies?state=inbox&limit=1&probe=${at}`).then(() => {
          kept.answered = at;
        });
      });
      document.body.append(button);
    });
    for (const variant of ["bare", "settled"] as const) {
      let missed = 0;
      const tries = 60;
      for (let at = variant === "bare" ? 0 : 1000, left = tries; left > 0; at += 1, left -= 1) {
        await page.evaluate((next) => {
          (window as unknown as { probe: number }).probe = next;
          document.getElementById("probe")?.focus();
        }, at);
        let held = false;
        const url = new RegExp(`probe=${at}$`);
        const handler = async (route: Route) => {
          held = true;
          await route.continue();
        };
        await page.route(url, handler);
        if (variant === "settled") await frameAndTask(page);
        await page.keyboard.press("Enter");
        await expect
          .poll(() => page.evaluate(() => (window as unknown as { answered: number }).answered))
          .toBe(at);
        if (!held) missed += 1;
        await page.unroute(url, handler);
      }
      console.log(`PROBE1061 ${variant} tries ${tries} missed ${missed}`);
    }
  } finally {
    await alice.close();
  }
});
