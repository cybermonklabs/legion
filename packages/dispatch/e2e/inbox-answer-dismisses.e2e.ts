/** @stack real
 *  Dispatch dismisses an ask's thread on the reader's own answer, keeps a thread in the Inbox on
 *  their own reply, and lists a dismissed thread again, unread, after someone else writes. The
 *  page re-reads those writes and moves focus after its held Send completes. */
import { inboxThreadRow, type MyRepliesResponse } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  dismissInbox,
  listMyReplies,
  replyToMessageDelivery,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { isDismissedPage, pageIds } from "./dismissed-seed";
import { row } from "./dismissed-view";
import { describeFocus, frameAndTask, holdsFocus, tabWalk } from "./focus";
import {
  backToList,
  headControls,
  inboxList,
  inboxPane,
  listScrollTop,
  paneScroller,
  readingViewOf,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { inboxAnswerAsks, inboxRead } from "./pick-writes";
import { sql } from "./psql";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { spendPageClock } from "./round-trips";
import { type BrowserContext, expect, type Locator, type Page, type Request, test } from "./test";
import { isLiveSocket } from "./traffic";
import { asUser } from "./users";

const DISMISS_PATH = "/api/v1/me/inbox/dismiss";

function watchDismisses(page: Page): Request[] {
  const posted: Request[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === DISMISS_PATH) {
      posted.push(request);
    }
  });
  return posted;
}

async function inboxPage(
  context: BrowserContext,
  address = "/",
  width = SPLIT_WIDTH
): Promise<Page> {
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width });
  await page.goto(address);
  return page;
}

async function expectDismissed(context: BrowserContext, id: string): Promise<void> {
  const dismissed = await inboxPage(context, "/?show=dismissed");
  try {
    await expect(row(dismissed, id)).toBeVisible();
  } finally {
    await dismissed.close();
  }
}

async function expectNotDismissed(context: BrowserContext, ids: readonly string[]): Promise<void> {
  const dismissed = await context.newPage();
  try {
    const read = dismissed.waitForResponse((response) => isDismissedPage(response));
    await dismissed.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await dismissed.goto("/?show=dismissed");
    const response = await read;
    expect(response.ok()).toBe(true);
    const listed = pageIds((await response.json()) as MyRepliesResponse);
    await expect(inboxList(dismissed)).toBeVisible();
    await frameAndTask(dismissed);
    for (const id of ids) {
      expect(listed).not.toContain(id);
      await expect(row(dismissed, id)).toHaveCount(0);
    }
  } finally {
    await dismissed.close();
  }
}

function inboxReadAfter(page: Page, after: Promise<unknown>): Promise<void> {
  let asking = false;
  const read = Promise.withResolvers<void>();
  void after.then(() => {
    asking = true;
  }, read.reject);
  const listen = (request: Request) => {
    if (asking && request.method() === "GET" && inboxRead(new URL(request.url()))) {
      void request
        .response()
        .then((response) => response?.finished())
        .then(() => read.resolve(), read.reject);
    }
  };
  page.on("request", listen);
  const stop = () => page.off("request", listen);
  void read.promise.then(stop, stop);
  return read.promise;
}

async function holdCommittedPost(page: Page, path: string) {
  const committed = Promise.withResolvers<boolean>();
  const held = Promise.withResolvers<void>();
  await page.route(`**${path}`, async (route) => {
    if (route.request().method() !== "POST") {
      await route.continue();
      return;
    }
    const response = await route.fetch();
    committed.resolve(response.ok());
    await held.promise;
    await route.fulfill({ response });
  });
  return { committed: committed.promise, release: held.resolve };
}

async function listedThread(id: string) {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  return (rows ?? []).map(inboxThreadRow).find((listed) => listed.thread_id === id);
}

async function expectKeptRead(context: BrowserContext, page: Page, id: string, rowId: string) {
  const listed = await listedThread(id);
  expect(listed, `alice's Inbox row of ${rowId} after her own reply`).toMatchObject({
    unread: false,
    unread_count: 0,
  });
  if (page.viewportSize()?.width === SPLIT_WIDTH) {
    await expect(row(page, rowId)).toHaveAttribute("data-inbox-selected", "true");
    await expect(row(page, rowId).getByRole("img", { exact: true, name: "Unread" })).toHaveCount(0);
  } else {
    await expect(readingViewOf(page, rowId)).toBeVisible();
  }
  await expect(page.getByText("This item left your Inbox.")).toHaveCount(0);
  await expectNotDismissed(context, [rowId]);
}

async function expectHandedTo(page: Page, id: string) {
  if (page.viewportSize()?.width === SPLIT_WIDTH) {
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
  } else {
    await expect(readingViewOf(page, id)).toBeVisible();
  }
}

async function seedAskWithReaderThread(issueKey: string, question: string): Promise<string> {
  const ask = await createAsk(
    issueKey,
    { options: [{ label: "Ship" }, { label: "Hold" }], question },
    asSession()
  );
  await createComment(issueKey, { ask_id: ask.id, body: "Which way does the canary go?" });
  await createComment(issueKey, { ask_id: ask.id, body: "East first." }, { login: "bob" });
  return ask.id;
}

async function seedApprovalWithReaderThread(title: string): Promise<string> {
  const issue = await createIssue({ project: "CORE", spec: "Roll the canary east first.", title });
  const { ask } = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, asSession()));
  await createComment(issue.key, { ask_id: ask.id, body: "Is the rollback written down?" });
  await createComment(issue.key, { ask_id: ask.id, body: "Under Rollback." }, { login: "bob" });
  return ask.id;
}

// SLOW(>=2s): an answer, an Approve and two replies sent from the pane or the reading view, then
for (const width of [SPLIT_WIDTH, 390] as const) {
  test(`an answer or an Approve takes its thread out and selects the next row, and a reply keeps its thread, until somebody else writes, at ${width} px`, async ({
    browser,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
    const ask = await seedAskWithReaderThread(issue.key, "Ship the canary today?");
    const approval = await seedApprovalWithReaderThread("Canary rollout plan");
    const comment = await seedCommentThread(issue.key, "Who holds the pager?", "I do, until six.");
    const agent = await seedAgentThread({ body: "Is the mirror warm?", replies: ["Warming it."] });

    const alice = await asUser(browser, "alice");
    try {
      const page = await inboxPage(alice, "/", width);
      const dismisses = watchDismisses(page);
      const ownThreadRows = await sql(
        `select count(*) from user_threads where login = 'alice' and thread_id in ('${ask}', '${approval}') and kind = 'ask' and replied_at is not null and dismissed_at is null`
      );
      expect(
        Number(ownThreadRows),
        "alice's own rows of the asks' threads before she answers"
      ).toBe(2);
      const listed = inboxList(page).locator("[data-inbox-row]");
      await expect(listed).toHaveCount(4);
      for (const [place, id] of [agentRowId(agent), replyRowId(comment), approval, ask].entries()) {
        await expect(listed.nth(place)).toHaveAttribute("data-inbox-row", id);
      }

      await selectRow(page, ask);
      const pane = inboxPane(page);
      await pane.getByRole("radio", { name: "Ship" }).check();
      const answered = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/asks/${ask}/answer`
      );
      const refreshed = inboxReadAfter(page, answered);
      await pane.getByRole("button", { exact: true, name: "Answer" }).click();
      await refreshed;
      await frameAndTask(page);
      await expect(
        inboxList(page).locator(`[data-inbox-row="${ask}"], [data-inbox-row="${replyRowId(ask)}"]`),
        "the rows of the answered ask the Inbox still draws after its refresh"
      ).toHaveCount(0);
      await expectHandedTo(page, approval);
      await expectDismissed(alice, replyRowId(ask));

      const approved = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/asks/${approval}/answer`
      );
      const afterApprove = inboxReadAfter(page, approved);
      await (await headControls(page))
        .getByRole("button", { exact: true, name: "Approve" })
        .click();
      expect((await approved).ok()).toBe(true);
      await afterApprove;
      await frameAndTask(page);
      await expect(
        inboxList(page).locator(
          `[data-inbox-row="${approval}"], [data-inbox-row="${replyRowId(approval)}"]`
        ),
        "the rows of the approved request the Inbox still draws after its refresh"
      ).toHaveCount(0);
      await expectHandedTo(page, replyRowId(comment));
      await expectDismissed(alice, replyRowId(approval));

      const replied = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/issues/${issue.key}/comments`
      );
      const afterReply = inboxReadAfter(page, replied);
      await pane.getByRole("textbox", { name: "Reply" }).fill("Then I take it from six.");
      await pane.getByRole("button", { name: "Send" }).click();
      expect((await replied).ok()).toBe(true);
      await afterReply;
      await frameAndTask(page);
      await expectKeptRead(alice, page, comment, replyRowId(comment));

      await selectRow(page, agentRowId(agent));
      const sent = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname ===
            `/api/v2/agents/${THREAD_SESSION.session_id}/comments`
      );
      const afterSend = inboxReadAfter(page, sent);
      await pane.getByRole("textbox", { name: "Reply" }).fill("Tell me when it is warm.");
      await pane.getByRole("button", { name: "Send" }).click();
      expect((await sent).ok()).toBe(true);
      await afterSend;
      await frameAndTask(page);
      await expectKeptRead(alice, page, agent, agentRowId(agent));

      expect(dismisses).toHaveLength(0);

      if (width === SPLIT_WIDTH) {
        await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
        await frameAndTask(page);
      }
      await backToList(page);
      await expect(page).toHaveURL("/");
      await expect(inboxList(page)).toBeVisible();
      await expect(pane).toHaveCount(0);

      await createComment(issue.key, { body: "Six it is.", reply_to: comment }, asSession());
      await createComment(issue.key, { ask_id: ask, body: "Shipping east now." }, { login: "bob" });
      await replyToMessageDelivery(agent, { attempt: 1, body: "Warm now." }, sessionActor(), {
        followUp: true,
      });
      for (const id of [replyRowId(ask), replyRowId(comment), agentRowId(agent)]) {
        await expect(row(page, id)).toBeVisible();
        await expect(row(page, id).getByRole("img", { exact: true, name: "Unread" })).toBeVisible();
      }
      await expect(pane).toHaveCount(0);
      await expectNotDismissed(alice, [replyRowId(ask), replyRowId(comment), agentRowId(agent)]);
    } finally {
      await alice.close();
    }
  });
}

const FOCUS_WIDTH = 1440;

async function selectWithKeys(page: Page, id: string): Promise<void> {
  await expect(selectedRow(page)).toHaveCount(1);
  const ids = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((drawn) => drawn.getAttribute("data-inbox-row")));
  const from = ids.indexOf(await selectedRow(page).getAttribute("data-inbox-row"));
  const to = ids.indexOf(id);
  expect(to, `${id} among the rows ${ids.join(", ")}`).toBeGreaterThanOrEqual(0);
  for (let at = from; at !== to; at += to > from ? 1 : -1) {
    await page.keyboard.press(to > from ? "j" : "k");
  }
  await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
}

function heldAttributes(
  send: Locator
): Promise<{ "aria-disabled": string | null; disabled: boolean }> {
  return send.evaluate((button) => ({
    "aria-disabled": button.getAttribute("aria-disabled"),
    disabled: button.hasAttribute("disabled"),
  }));
}

async function expectHeldWithTheFocus(page: Page, send: Locator, what: string): Promise<void> {
  await expect
    .poll(() => heldAttributes(send), { message: `${what} while its write is out` })
    .toEqual({ "aria-disabled": "true", disabled: false });
  expect(
    await holdsFocus(send),
    `while ${what} is held the focus is on ${await describeFocus(page)}`
  ).toBe(true);
}

function requestsOut(context: BrowserContext): ReadonlySet<Request> {
  const out = new Set<Request>();
  context.on("request", (request) => {
    if (!isLiveSocket(new URL(request.url()))) out.add(request);
  });
  context.on("requestfinished", (request) => out.delete(request));
  context.on("requestfailed", (request) => out.delete(request));
  return out;
}

async function spendTwoSecondsHeld(
  page: Page,
  out: ReadonlySet<Request>,
  held: string
): Promise<void> {
  await spendPageClock(
    page,
    2_000,
    () =>
      [...out].filter(
        (request) => request.method() !== "POST" || new URL(request.url()).pathname !== held
      ).length,
    0,
    `a request the page sent while the POST to ${held} was held is still unanswered`
  );
  await frameAndTask(page);
}

async function expectTheColumnStop(
  page: Page,
  shows: Record<string, string>,
  left: string,
  scrollBefore: { page: number; list: number; pane: number }
): Promise<void> {
  await frameAndTask(page);
  const scroller = paneScroller(page);
  await expect(scroller).toBeFocused();
  expect(
    await holdsFocus(scroller),
    `the focus is on the column's own stop, the region named Question body; it is on ${await describeFocus(page)}`
  ).toBe(true);
  await expect(inboxPane(page).getByRole("region", { name: "Question body" })).toHaveAttribute(
    "data-testid",
    "inbox-pane-scroller"
  );
  const opensWithHead = await scroller.evaluate((stop) => {
    const card = stop.closest("article[data-ask-card], article[data-inbox-thread-card]");
    const head = stop.querySelector("[data-ask-card-head]");
    const first = stop.querySelector("[data-inbox-pane-content]")?.firstElementChild;
    return (
      card?.closest('[data-testid="inbox-pane"]') != null &&
      head != null &&
      first?.contains(head) === true
    );
  });
  expect(opensWithHead, "the focused pane scroller opens with its card's head").toBe(true);
  await expect(selectedRow(page)).toHaveCount(1);
  const next = (await selectedRow(page).getAttribute("data-inbox-row")) ?? "";
  expect(next, "the row the Inbox selected next").not.toBe(left);
  await expect(scroller).toContainText(shows[next] ?? `the words of ${next}`);
  await expect(scroller).not.toContainText(shows[left] ?? `the words of ${left}`);
  expect(await page.evaluate(() => window.scrollY), "the page's scroll position").toBe(
    scrollBefore.page
  );
  expect(await listScrollTop(page), "the list's scroll position").toBe(scrollBefore.list);
  expect(await scroller.evaluate((stop) => stop.scrollTop), "the pane's scroll position").toBe(
    scrollBefore.pane
  );
}

async function scrollPositions(page: Page) {
  return {
    list: await listScrollTop(page),
    page: await page.evaluate(() => window.scrollY),
    pane: await paneScroller(page).evaluate((stop) => stop.scrollTop),
  };
}

// SLOW(>=2s): four threads seeded, and two Sends held while the keyboard alone reaches each
test("the focus after an own Answer goes to the column's own stop, and after an own reply stays on its Send", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const firstQuestion = "Ship the canary today?";
  const secondQuestion = "Widen the canary tomorrow?";
  const first = await seedAskWithReaderThread(issue.key, firstQuestion);
  const second = await seedAskWithReaderThread(issue.key, secondQuestion);
  const pager = "Who holds the pager?";
  const runbook = "Is the runbook current?";
  const thread = await seedCommentThread(issue.key, pager, "I do, until six.");
  const other = await seedCommentThread(issue.key, runbook, "It was checked last week.");
  const shows: Record<string, string> = {
    [first]: firstQuestion,
    [second]: secondQuestion,
    [replyRowId(thread)]: pager,
    [replyRowId(other)]: runbook,
  };

  const alice = await asUser(browser, "alice");
  try {
    await alice.clock.install();
    const out = requestsOut(alice);
    const page = await inboxPage(alice, "/", FOCUS_WIDTH);
    for (const id of Object.keys(shows)) {
      await expect(row(page, id)).toBeVisible();
    }
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(4);
    await page.mouse.move(0, 0);
    await page.locator("body").focus();
    const pane = inboxPane(page);

    const answerPath = `/api/v1/asks/${first}/answer`;
    const answer = await holdCommittedPost(page, answerPath);

    await selectWithKeys(page, first);
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const ship = pane.getByRole("radio", { name: "Ship" });
    await expect(ship).toBeVisible();
    await tabWalk(page, 40)(ship, "Tab reaches the Ship option");
    await page.keyboard.press("Space");
    await expect(ship).toBeChecked();
    const send = pane.getByRole("button", { name: /^Answer(ing…)?$/ });
    await tabWalk(page, 40)(send, "Tab reaches the answer's Send");
    const scrollBefore = await scrollPositions(page);
    const withoutAsk = page.waitForResponse(async (response) => {
      if (
        response.request().method() !== "GET" ||
        !inboxRead(new URL(response.url())) ||
        !response.ok()
      ) {
        return false;
      }
      return !inboxAnswerAsks(await response.json()).some((row) => row.id === first);
    });
    await page.keyboard.press("Enter");
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    expect(await answer.committed).toBe(true);
    await withoutAsk;
    await expect(row(page, first)).toHaveCount(0);
    await expectHeldWithTheFocus(page, send, "the answer's Send after the live read");
    await spendTwoSecondsHeld(page, out, answerPath);
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    answer.release();

    await expect(row(page, first)).toHaveCount(0);
    await expectTheColumnStop(page, shows, first, scrollBefore);

    const replyPath = `/api/v1/issues/${issue.key}/comments`;
    const reply = await holdCommittedPost(page, replyPath);
    await selectWithKeys(page, replyRowId(thread));
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const box = pane.getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
    await expect(box).toBeEditable();
    await expect(paneScroller(page)).toBeFocused();
    await tabWalk(page, 40)(box, "Tab reaches the reply box");
    await page.keyboard.type("Then I take it from six.");
    const replySend = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await tabWalk(page, 40)(replySend, "Tab reaches the reply box's Send");
    await expect(replySend).not.toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("Enter");
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    expect(await reply.committed).toBe(true);
    const otherRow = await listedThread(other);
    if (otherRow === undefined || otherRow.kind === "agent") {
      throw new Error(`alice's Inbox does not list the comment thread ${other}`);
    }
    await dismissInbox({
      seen_replies: { [replyRowId(other)]: { version: otherRow.version } },
      threads: [replyRowId(other)],
    });
    await expect(row(page, replyRowId(other))).toHaveCount(0);
    await frameAndTask(page);
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    await spendTwoSecondsHeld(page, out, replyPath);
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    reply.release();

    await expect(box).toHaveValue("");
    await expect(row(page, replyRowId(thread))).toHaveAttribute("data-inbox-selected", "true");
    await expect(replySend).toBeFocused();
    await expect(pane).toContainText(pager);
  } finally {
    await alice.close();
  }
});

test("an answer's Send keeps the focus in the column's foot while the Inbox is read again, and the next question's stop is the only one to have it after", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const first = await seedAskWithReaderThread(issue.key, "Ship the canary today?");
  const second = await seedAskWithReaderThread(issue.key, "Widen the canary tomorrow?");

  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice, "/", FOCUS_WIDTH);
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(2);
    await page.mouse.move(0, 0);
    await selectWithKeys(page, first);
    const pane = inboxPane(page);
    await pane.getByRole("radio", { name: "Ship" }).check();
    const send = pane.getByRole("button", { exact: true, name: "Answer" });
    await expect(send).toBeEnabled();

    const answerPath = `/api/v1/asks/${first}/answer`;
    const answer = await holdCommittedPost(page, answerPath);
    const answeredRead = page.waitForResponse(
      async (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === `/api/v1/asks/${first}` &&
        response.ok() &&
        ((await response.json()) as { ask: { state: string } }).ask.state === "answered"
    );
    await send.focus();
    await send.evaluate((button) => {
      const reached: string[] = [];
      Reflect.set(window, "pressedSend", button);
      Reflect.set(window, "focusReached", reached);
      document.addEventListener("focusin", ({ target }) => {
        const node = target as HTMLElement;
        const card = node.closest("[data-ask-card]")?.getAttribute("data-ask-card");
        reached.push(`${node.getAttribute("aria-label") ?? node.textContent} of ${card}`);
      });
    });
    await page.keyboard.press("Enter");
    expect(await answer.committed).toBe(true);
    await answeredRead;

    const readBack = Promise.withResolvers<void>();
    const asked = Promise.withResolvers<void>();
    await page.route(inboxRead, async (route) => {
      asked.resolve();
      await readBack.promise;
      await route.continue();
    });
    const landed = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === answerPath
    );
    answer.release();
    await landed;
    await asked.promise;
    await frameAndTask(page);
    await frameAndTask(page);
    expect(
      await page.evaluate(() => {
        const button = Reflect.get(window, "pressedSend") as HTMLElement;
        return {
          drawn: button.isConnected,
          focused: document.activeElement === button,
          inFoot: button.closest("[data-held-foot]") !== null,
          reached: Reflect.get(window, "focusReached"),
        };
      }),
      `the pressed Send while the Inbox is read again; the focus is on ${await describeFocus(page)}`
    ).toEqual({ drawn: true, focused: true, inFoot: true, reached: [] });

    readBack.resolve();
    await expect(row(page, first)).toHaveCount(0);
    await expect(row(page, second)).toHaveAttribute("data-inbox-selected", "true");
    await expect(paneScroller(page)).toBeFocused();
    await frameAndTask(page);
    expect(await page.evaluate(() => Reflect.get(window, "focusReached"))).toEqual([
      `Question body of ${second}`,
    ]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the browser waits for a live read after a committed reply before releasing the POST.
test("a reply keeps its row and its reading view on a phone while its response is held @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const thread = await seedCommentThread(issue.key, "Who holds the pager?", "I do, until six.");
  const next = await seedCommentThread(issue.key, "Who holds the runbook?", "I do.");
  const alice = await asUser(browser, "alice");
  try {
    const page = await inboxPage(alice, "/", 390);
    await expect(row(page, replyRowId(next))).toBeVisible();
    await selectRow(page, replyRowId(thread));
    const post = await holdCommittedPost(page, `/api/v1/issues/${issue.key}/comments`);
    try {
      const pane = inboxPane(page);
      await pane.getByRole("textbox", { name: "Reply" }).fill("Then I take it from six.");
      const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
      await expect(send).not.toHaveAttribute("aria-disabled", "true");
      await send.focus();
      const live = inboxReadAfter(page, post.committed);
      await page.keyboard.press("Enter");
      expect(await post.committed).toBe(true);
      await createComment(issue.key, { body: "Runbook updated.", reply_to: next }, asSession());
      await live;
      await frameAndTask(page);
      expect(await listedThread(thread), "alice's row of the thread after her reply").toMatchObject(
        {
          unread: false,
        }
      );
      await expect(readingViewOf(page, replyRowId(thread))).toBeVisible();
      await expectHeldWithTheFocus(page, send, "the phone reply's Send after the live read");
      await expect(page.getByText("This item left your Inbox.")).toHaveCount(0);
    } finally {
      post.release();
    }
    await expect(readingViewOf(page, replyRowId(thread))).toBeVisible();
    await expect(page.getByText("This item left your Inbox.")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("PROBE10 old the focus after an own Answer goes to the column's own stop, and after an own reply stays on its Send", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const firstQuestion = "Ship the canary today?";
  const secondQuestion = "Widen the canary tomorrow?";
  const first = await seedAskWithReaderThread(issue.key, firstQuestion);
  const second = await seedAskWithReaderThread(issue.key, secondQuestion);
  const pager = "Who holds the pager?";
  const runbook = "Is the runbook current?";
  const thread = await seedCommentThread(issue.key, pager, "I do, until six.");
  const other = await seedCommentThread(issue.key, runbook, "It was checked last week.");
  const shows: Record<string, string> = {
    [first]: firstQuestion,
    [second]: secondQuestion,
    [replyRowId(thread)]: pager,
    [replyRowId(other)]: runbook,
  };

  const alice = await asUser(browser, "alice");
  try {
    await alice.clock.install();
    const out = requestsOut(alice);
    const typed = Promise.withResolvers<void>();
    await alice.route(/\/api\/v1\/comments\//, async (route) => {
      const from = Date.now();
      const path = new URL(route.request().url()).pathname;
      if (path.includes(thread)) await typed.promise;
      console.log(`PROBE10 held ${route.request().method()} ${path.includes(thread) ? "the thread" : "another"} ${Date.now() - from} ms`);
      await route.continue().catch(() => {});
    });
    const page = await inboxPage(alice, "/", FOCUS_WIDTH);
    for (const id of Object.keys(shows)) {
      await expect(row(page, id)).toBeVisible();
    }
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(4);
    await page.mouse.move(0, 0);
    await page.locator("body").focus();
    const pane = inboxPane(page);

    const answerPath = `/api/v1/asks/${first}/answer`;
    const answer = await holdCommittedPost(page, answerPath);

    await selectWithKeys(page, first);
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const ship = pane.getByRole("radio", { name: "Ship" });
    await expect(ship).toBeVisible();
    await tabWalk(page, 40)(ship, "Tab reaches the Ship option");
    await page.keyboard.press("Space");
    await expect(ship).toBeChecked();
    const send = pane.getByRole("button", { name: /^Answer(ing…)?$/ });
    await tabWalk(page, 40)(send, "Tab reaches the answer's Send");
    const scrollBefore = await scrollPositions(page);
    const withoutAsk = page.waitForResponse(async (response) => {
      if (
        response.request().method() !== "GET" ||
        !inboxRead(new URL(response.url())) ||
        !response.ok()
      ) {
        return false;
      }
      return !inboxAnswerAsks(await response.json()).some((row) => row.id === first);
    });
    await page.keyboard.press("Enter");
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    expect(await answer.committed).toBe(true);
    await withoutAsk;
    await expect(row(page, first)).toHaveCount(0);
    await expectHeldWithTheFocus(page, send, "the answer's Send after the live read");
    await spendTwoSecondsHeld(page, out, answerPath);
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    answer.release();

    await expect(row(page, first)).toHaveCount(0);
    await expectTheColumnStop(page, shows, first, scrollBefore);

    const replyPath = `/api/v1/issues/${issue.key}/comments`;
    const reply = await holdCommittedPost(page, replyPath);
    await selectWithKeys(page, replyRowId(thread));
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const box = pane.getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
    await expect(box).toBeEditable();
    await expect(paneScroller(page)).toBeFocused();
    await tabWalk(page, 40)(box, "Tab reaches the reply box");
    setTimeout(() => typed.resolve(), 3000);
    await page.keyboard.type("Then I take it from six.");
    const replySend = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await tabWalk(page, 40)(replySend, "Tab reaches the reply box's Send");
    await page.keyboard.press("Enter");
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    expect(await reply.committed).toBe(true);
    const otherRow = await listedThread(other);
    if (otherRow === undefined || otherRow.kind === "agent") {
      throw new Error(`alice's Inbox does not list the comment thread ${other}`);
    }
    await dismissInbox({
      seen_replies: { [replyRowId(other)]: { version: otherRow.version } },
      threads: [replyRowId(other)],
    });
    await expect(row(page, replyRowId(other))).toHaveCount(0);
    await frameAndTask(page);
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    await spendTwoSecondsHeld(page, out, replyPath);
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    reply.release();

    await expect(box).toHaveValue("");
    await expect(row(page, replyRowId(thread))).toHaveAttribute("data-inbox-selected", "true");
    await expect(replySend).toBeFocused();
    await expect(pane).toContainText(pager);
  } finally {
    await alice.close();
  }
});

test("PROBE10 new the focus after an own Answer goes to the column's own stop, and after an own reply stays on its Send", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const firstQuestion = "Ship the canary today?";
  const secondQuestion = "Widen the canary tomorrow?";
  const first = await seedAskWithReaderThread(issue.key, firstQuestion);
  const second = await seedAskWithReaderThread(issue.key, secondQuestion);
  const pager = "Who holds the pager?";
  const runbook = "Is the runbook current?";
  const thread = await seedCommentThread(issue.key, pager, "I do, until six.");
  const other = await seedCommentThread(issue.key, runbook, "It was checked last week.");
  const shows: Record<string, string> = {
    [first]: firstQuestion,
    [second]: secondQuestion,
    [replyRowId(thread)]: pager,
    [replyRowId(other)]: runbook,
  };

  const alice = await asUser(browser, "alice");
  try {
    await alice.clock.install();
    const out = requestsOut(alice);
    const typed = Promise.withResolvers<void>();
    await alice.route(/\/api\/v1\/comments\//, async (route) => {
      const from = Date.now();
      const path = new URL(route.request().url()).pathname;
      if (path.includes(thread)) await typed.promise;
      console.log(`PROBE10 held ${route.request().method()} ${path.includes(thread) ? "the thread" : "another"} ${Date.now() - from} ms`);
      await route.continue().catch(() => {});
    });
    const page = await inboxPage(alice, "/", FOCUS_WIDTH);
    for (const id of Object.keys(shows)) {
      await expect(row(page, id)).toBeVisible();
    }
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(4);
    await page.mouse.move(0, 0);
    await page.locator("body").focus();
    const pane = inboxPane(page);

    const answerPath = `/api/v1/asks/${first}/answer`;
    const answer = await holdCommittedPost(page, answerPath);

    await selectWithKeys(page, first);
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const ship = pane.getByRole("radio", { name: "Ship" });
    await expect(ship).toBeVisible();
    await tabWalk(page, 40)(ship, "Tab reaches the Ship option");
    await page.keyboard.press("Space");
    await expect(ship).toBeChecked();
    const send = pane.getByRole("button", { name: /^Answer(ing…)?$/ });
    await tabWalk(page, 40)(send, "Tab reaches the answer's Send");
    const scrollBefore = await scrollPositions(page);
    const withoutAsk = page.waitForResponse(async (response) => {
      if (
        response.request().method() !== "GET" ||
        !inboxRead(new URL(response.url())) ||
        !response.ok()
      ) {
        return false;
      }
      return !inboxAnswerAsks(await response.json()).some((row) => row.id === first);
    });
    await page.keyboard.press("Enter");
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    expect(await answer.committed).toBe(true);
    await withoutAsk;
    await expect(row(page, first)).toHaveCount(0);
    await expectHeldWithTheFocus(page, send, "the answer's Send after the live read");
    await spendTwoSecondsHeld(page, out, answerPath);
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    answer.release();

    await expect(row(page, first)).toHaveCount(0);
    await expectTheColumnStop(page, shows, first, scrollBefore);

    const replyPath = `/api/v1/issues/${issue.key}/comments`;
    const reply = await holdCommittedPost(page, replyPath);
    await selectWithKeys(page, replyRowId(thread));
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const box = pane.getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
    await expect(box).toBeEditable();
    await expect(paneScroller(page)).toBeFocused();
    await tabWalk(page, 40)(box, "Tab reaches the reply box");
    setTimeout(() => typed.resolve(), 3000);
    await page.keyboard.type("Then I take it from six.");
    const replySend = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
    await tabWalk(page, 40)(replySend, "Tab reaches the reply box's Send");
    await expect(replySend).not.toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("Enter");
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    expect(await reply.committed).toBe(true);
    const otherRow = await listedThread(other);
    if (otherRow === undefined || otherRow.kind === "agent") {
      throw new Error(`alice's Inbox does not list the comment thread ${other}`);
    }
    await dismissInbox({
      seen_replies: { [replyRowId(other)]: { version: otherRow.version } },
      threads: [replyRowId(other)],
    });
    await expect(row(page, replyRowId(other))).toHaveCount(0);
    await frameAndTask(page);
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    await spendTwoSecondsHeld(page, out, replyPath);
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    reply.release();

    await expect(box).toHaveValue("");
    await expect(row(page, replyRowId(thread))).toHaveAttribute("data-inbox-selected", "true");
    await expect(replySend).toBeFocused();
    await expect(pane).toContainText(pager);
  } finally {
    await alice.close();
  }
});
