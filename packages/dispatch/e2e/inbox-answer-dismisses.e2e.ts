/** @stack real
 *  Dispatch dismisses an ask's thread on the reader's own answer, keeps a thread in the Inbox on
 *  their own reply, and lists a dismissed thread again, unread, after someone else writes. The
 *  page re-reads those writes and moves focus after its held Send completes. */
import { inboxThreadRow } from "@legion/contracts";
import type { InboxRow, MyRepliesResponse } from "../web/src/api/types";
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
import { sql } from "./psql";
import { READING_PANE_WIDTH } from "./reading-pane";
import { spendPageClock } from "./round-trips";
import { type BrowserContext, expect, type Locator, type Page, type Request, test } from "./test";
import { isLiveSocket } from "./traffic";
import { asUser } from "./users";

/** The route a Dismiss press posts to, which no answer or reply may post to. */
const DISMISS_PATH = "/api/v1/me/inbox/dismiss";

/** Every `POST` to the dismiss route the page makes. */
function watchDismisses(page: Page): Request[] {
  const posted: Request[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === DISMISS_PATH) {
      posted.push(request);
    }
  });
  return posted;
}

/** The Inbox at a width that draws the reading pane. */
async function inboxPage(
  context: BrowserContext,
  address = "/",
  width = READING_PANE_WIDTH
): Promise<Page> {
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width });
  await page.goto(address);
  return page;
}

/** Reads `id` in the Dismissed view, on a page of its own, so the Inbox page keeps its state. */
async function expectDismissed(context: BrowserContext, id: string): Promise<void> {
  const dismissed = await inboxPage(context, "/?show=dismissed");
  try {
    await expect(row(dismissed, id)).toBeVisible();
  } finally {
    await dismissed.close();
  }
}

/** Proves the returned threads are absent, after the Dismissed page has read successfully. */
async function expectNotDismissed(context: BrowserContext, ids: readonly string[]): Promise<void> {
  const dismissed = await context.newPage();
  try {
    const read = dismissed.waitForResponse((response) => isDismissedPage(response));
    await dismissed.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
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

/** Resolves once the page's own read of its Inbox's rows (`GET /api/v1/me/replies?state=inbox`),
 *  asked once `after` has resolved, has answered: the page's refresh after a write. */
function inboxReadAfter(page: Page, after: Promise<unknown>): Promise<void> {
  let asking = false;
  const read = Promise.withResolvers<void>();
  void after.then(() => {
    asking = true;
  }, read.reject);
  const listen = (request: Request) => {
    const url = new URL(request.url());
    if (
      asking &&
      request.method() === "GET" &&
      url.pathname === "/api/v1/me/replies" &&
      url.searchParams.get("state") === "inbox"
    ) {
      void request
        .response()
        .then((response) => response?.finished())
        .then(() => read.resolve(), read.reject);
    }
  };
  page.on("request", listen);
  // Later refreshes may still be out when the context closes; they no longer belong to this wait.
  const stop = () => page.off("request", listen);
  void read.promise.then(stop, stop);
  return read.promise;
}

/** Commits the real POST but delays its response to this page, not its live read. */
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

/** The reader's own Inbox row of thread `id` as the server lists it now, under `state=inbox`. */
async function listedThread(id: string) {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  return (rows ?? []).map(inboxThreadRow).find((listed) => listed.thread_id === id);
}

/** That the reader's own reply in thread `id` (its row `rowId`) kept the thread in their Inbox:
 *  the server lists it, read, the Dismissed view does not, and the page draws its row with no
 *  unread mark, selected beside the column, or open in the reading view below 1280 px. */
async function expectKeptRead(context: BrowserContext, page: Page, id: string, rowId: string) {
  const listed = await listedThread(id);
  expect(listed, `alice's Inbox row of ${rowId} after her own reply`).toMatchObject({
    unread: false,
    unread_count: 0,
  });
  if (page.viewportSize()?.width === READING_PANE_WIDTH) {
    await expect(row(page, rowId)).toHaveAttribute("data-inbox-selected", "true");
    await expect(row(page, rowId).getByRole("img", { exact: true, name: "Unread" })).toHaveCount(0);
  } else {
    await expect(readingViewOf(page, rowId)).toBeVisible();
  }
  await expect(page.getByText("This item left your Inbox.")).toHaveCount(0);
  await expectNotDismissed(context, [rowId]);
}

/** That the Inbox moved the selection to row `id` by itself once the reader's own Answer or
 *  Approve took the selected row away: selected beside the column, or open in the reading view
 *  below 1280 px. */
async function expectHandedTo(page: Page, id: string) {
  if (page.viewportSize()?.width === READING_PANE_WIDTH) {
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
  } else {
    await expect(readingViewOf(page, id)).toBeVisible();
  }
}

/**
 * An ask that waits on the reader, whose thread they wrote in before and bob replied in after
 * them, so they hold a row of that thread. Its issue is assigned to them.
 */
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

/**
 * A request to approve the spec of a new issue of CORE, which waits on the reader, and whose
 * thread they wrote in before and bob replied in after them, as `seedAskWithReaderThread`'s.
 */
async function seedApprovalWithReaderThread(title: string): Promise<string> {
  const issue = await createIssue({ project: "CORE", spec: "Roll the canary east first.", title });
  const { ask } = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, asSession()));
  await createComment(issue.key, { ask_id: ask.id, body: "Is the rollback written down?" });
  await createComment(issue.key, { ask_id: ask.id, body: "Under Rollback." }, { login: "bob" });
  return ask.id;
}

// SLOW(>=2s): an answer, an Approve and two replies sent from the pane or the reading view, then
// three replies by others waited back live; the Dismissed view is read five times, each on a page
// of its own.
for (const width of [READING_PANE_WIDTH, 390] as const) {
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
      // The reader holds a row of each ask's thread, with bob's reply after their own. The Inbox
      // draws no Reply row for either while the ask waits on them: it lists the ask instead.
      const ownThreadRows = await sql(
        `select count(*) from user_threads where login = 'alice' and thread_id in ('${ask}', '${approval}') and kind = 'ask' and replied_at is not null and dismissed_at is null`
      );
      expect(
        Number(ownThreadRows),
        "alice's own rows of the asks' threads before she answers"
      ).toBe(2);
      // Before: the Agent row, the comment thread, the approval request and the ask the reader is
      // waited on, newest first. So each row an own answer takes away is the list's last, and the
      // Inbox selects the row above it next.
      const listed = inboxList(page).locator("[data-inbox-row]");
      await expect(listed).toHaveCount(4);
      for (const [place, id] of [agentRowId(agent), replyRowId(comment), approval, ask].entries()) {
        await expect(listed.nth(place)).toHaveAttribute("data-inbox-row", id);
      }

      // The answer, in the reading pane or view. Once the page has read its threads again after
      // the answer landed, no row of that ask stays, neither its thread's nor, once the page's own
      // read of its asks is in too, the ask's; and the Inbox has selected the approval request
      // with no select in between. The thread stands in the Dismissed view.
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

      // The Approve, at the head of the approval request's pane, or under the reading view's More,
      // on the row the Inbox selected: no row of the request stays, the Inbox selects the comment
      // thread with no select in between, and the request's thread stands in the Dismissed view.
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

      // A reply in the box of the comment thread the Inbox selected, and in the Agent row's box,
      // keeps each in the Inbox: the row stays where it was, drawn read, and the selection does
      // not move.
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
            `/api/v1/agents/${THREAD_SESSION.session_id}/messages`
      );
      const afterSend = inboxReadAfter(page, sent);
      await pane.getByRole("textbox", { name: "Comment" }).fill("Tell me when it is warm.");
      await pane.getByRole("button", { name: "Send" }).click();
      expect((await sent).ok()).toBe(true);
      await afterSend;
      await frameAndTask(page);
      await expectKeptRead(alice, page, agent, agentRowId(agent));

      // No Dismiss press took anything out.
      expect(dismisses).toHaveLength(0);

      // Nothing open may mark a returning thread read. The Agent row the reply kept is still the
      // selection: beside the column the page narrows first, so that row opens in the reading
      // view, and at either width the reader goes back to the list, which clears the item.
      if (width === READING_PANE_WIDTH) {
        await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH - 1 });
        await frameAndTask(page);
      }
      await backToList(page);
      await expect(page).toHaveURL("/");
      await expect(inboxList(page)).toBeVisible();
      await expect(pane).toHaveCount(0);

      // The return: a session replies in the comment thread, bob in the ask's thread, and the
      // session to the direct message. With no reload each row is in the Inbox, carrying its own
      // unread mark, and out of the Dismissed view.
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

/** The width the focus test runs at: the reading-column layout, 1440 pixels wide. */
const FOCUS_WIDTH = 1440;

/** Moves the selection to `id` with the Inbox's own keys, `j` and `k`, from the row it is on. */
async function selectWithKeys(page: Page, id: string): Promise<void> {
  await expect(selectedRow(page)).toHaveCount(1);
  const ids = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((drawn) => drawn.getAttribute("data-inbox-row")));
  // The selection was read settled on one row by the line above, and the keys move it only
  // after this read, so one instant's answer is the row the moves start from.
  const from = ids.indexOf(await selectedRow(page).getAttribute("data-inbox-row"));
  const to = ids.indexOf(id);
  expect(to, `${id} among the rows ${ids.join(", ")}`).toBeGreaterThanOrEqual(0);
  for (let at = from; at !== to; at += to > from ? 1 : -1) {
    await page.keyboard.press(to > from ? "j" : "k");
  }
  await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
}

/** What a Send carries while its write is out. */
function heldAttributes(
  send: Locator
): Promise<{ "aria-disabled": string | null; disabled: boolean }> {
  return send.evaluate((button) => ({
    "aria-disabled": button.getAttribute("aria-disabled"),
    disabled: button.hasAttribute("disabled"),
  }));
}

/** Reads `send` held while its write is out: `aria-disabled`, never `disabled`, and the focus
 *  still on it. */
async function expectHeldWithTheFocus(page: Page, send: Locator, what: string): Promise<void> {
  await expect
    .poll(() => heldAttributes(send), { message: `${what} while its write is out` })
    .toEqual({ "aria-disabled": "true", disabled: false });
  expect(
    await holdsFocus(send),
    `while ${what} is held the focus is on ${await describeFocus(page)}`
  ).toBe(true);
}

/** The requests `context` sends from here on that have not yet ended, answered or failed, but its
 *  live socket's upgrade (`isLiveSocket`), which Playwright can report in flight for as long as the
 *  socket is open. */
function requestsOut(context: BrowserContext): ReadonlySet<Request> {
  const out = new Set<Request>();
  context.on("request", (request) => {
    if (!isLiveSocket(new URL(request.url()))) out.add(request);
  });
  context.on("requestfinished", (request) => out.delete(request));
  context.on("requestfailed", (request) => out.delete(request));
  return out;
}

/** Two seconds of the page's own clock spent at once while the POST to `held` is held: every page
 *  timer due in them fires (`spendPageClock`), every request the page has sent but that POST is
 *  answered, and a frame and a task pass, where a redraw or a focus hand-off any of it makes
 *  lands. Two seconds is longer than any redraw or focus hand-off the page makes on its own. */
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

/**
 * After a Send whose row left, a frame and a task on: the focus is on the column's own stop, the
 * pane's scroller, which is the region named Question body; the pane shows the row the Inbox
 * selected next, by the words `shows` names for it, and not the row that left; nothing scrolled.
 */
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
  const followsHead = await scroller.evaluate((stop) => {
    const head = stop.closest('[data-testid="inbox-pane"]')?.querySelector(":scope > header");
    return (
      head != null && (head.compareDocumentPosition(stop) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
    );
  });
  expect(followsHead, "the focused pane scroller follows the pane head").toBe(true);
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
// through j, k, l and Tab walks.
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
  // The comment thread whose reply box sends, and one more a live update takes away while that
  // Send is held.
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
    // The page's clock spends each Send's hold at once (`spendTwoSecondsHeld`): installed before
    // the page's first load, so every timer the page sets is the clock's.
    await alice.clock.install();
    const out = requestsOut(alice);
    const page = await inboxPage(alice, "/", FOCUS_WIDTH);
    for (const id of Object.keys(shows)) {
      await expect(row(page, id)).toBeVisible();
    }
    await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(4);
    // The pointer leaves the list, so the list does not hold a row under it where the reader last
    // saw it, and the keymap, bound once sign-in resolves, takes the keys from the body.
    await page.mouse.move(0, 0);
    await page.locator("body").focus();
    const pane = inboxPane(page);

    const answerPath = `/api/v1/asks/${first}/answer`;
    const answer = await holdCommittedPost(page, answerPath);

    // The keyboard alone: `j` and `k` select the first ask, `l` steps into its pane, Tab reaches
    // Ship, Space picks it, Tab reaches Answer, and Enter presses it.
    await selectWithKeys(page, first);
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    // Both seeded asks offer Ship, so `ship` names the answered ask's own card: another ask the
    // pane still shows would hold a Ship option too.
    const ship = pane.getByTestId(`ask-${first}`).getByRole("radio", { name: "Ship" });
    // `l` focuses the column at once, and the column draws the row from a read of that row alone,
    // which can answer after the focus moved: a Tab before it passes a column that holds no form
    // yet, and walks the whole page round before it comes back.
    await expect(ship).toBeVisible();
    await tabWalk(page, 40)(ship, "Tab reaches the Ship option");
    await page.keyboard.press("Space");
    await expect(ship).toBeChecked();
    // Answer reads "Answering…" while its write is out, so the button is matched by both labels.
    const send = pane.getByRole("button", { name: /^Answer(ing…)?$/ });
    await tabWalk(page, 40)(send, "Tab reaches the answer's Send");
    const scrollBefore = await scrollPositions(page);
    const withoutAsk = page.waitForResponse(async (response) => {
      if (
        response.request().method() !== "GET" ||
        new URL(response.url()).pathname !== "/api/v1/inbox" ||
        !response.ok()
      ) {
        return false;
      }
      return !((await response.json()) as InboxRow[]).some((row) => row.id === first);
    });
    await page.keyboard.press("Enter");
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    expect(await answer.committed).toBe(true);
    await withoutAsk;
    await expect(row(page, first)).toHaveCount(0);
    await expectHeldWithTheFocus(page, send, "the answer's Send after the live read");
    // The answer's response is held while the page's clock runs two seconds: Send must stay held,
    // with the focus on it, for the whole time its write is out.
    await spendTwoSecondsHeld(page, out, answerPath);
    await expectHeldWithTheFocus(page, send, "the answer's Send");
    answer.release();

    // Only the response lets the pane change and the focus move.
    await expect(row(page, first)).toHaveCount(0);
    await expectTheColumnStop(page, shows, first, scrollBefore);

    // The same with a reply box's Send, in the comment thread, held two seconds; while it is
    // held a live update takes another row away - the reader's Dismiss of the other thread, made
    // elsewhere - and the focus does not move.
    const replyPath = `/api/v1/issues/${issue.key}/comments`;
    const reply = await holdCommittedPost(page, replyPath);
    await selectWithKeys(page, replyRowId(thread));
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();
    const box = pane.getByRole("textbox", { name: "Reply" });
    // The Tab waits for the thread's Reply box, as for the ask's options above.
    await expect(box).toBeVisible();
    await tabWalk(page, 40)(box, "Tab reaches the reply box");
    await page.keyboard.type("Then I take it from six.");
    // The reply box's own Send, which reads "Sending…" while its write is out.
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
    // The reply's response is held while the page's clock runs two seconds: Send must stay held,
    // with the focus on it, for the whole time its write is out.
    await spendTwoSecondsHeld(page, out, replyPath);
    await expectHeldWithTheFocus(page, replySend, "the reply box's Send");
    reply.release();

    // The reply keeps its row, selected, with the column on it, and the focus on its Send.
    await expect(box).toHaveValue("");
    await expect(row(page, replyRowId(thread))).toHaveAttribute("data-inbox-selected", "true");
    await expect(replySend).toBeFocused();
    await expect(pane).toContainText(pager);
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
      await send.focus();
      const live = inboxReadAfter(page, post.committed);
      await page.keyboard.press("Enter");
      expect(await post.committed).toBe(true);
      // A write by somebody else in the other thread brings a live read while the reply is held.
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
