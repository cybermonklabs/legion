/** @stack real the `/ws/live` socket's own behaviour */
import { type FakeSession, setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  getIssue,
  getIssueEvents,
  patchIssue,
  publishAgentStreamFrame,
  rotateLiveSockets,
  setAgentStreamResponder,
} from "./api";
import { seedDeliveryFixture } from "./delivery-seed";
import { listTrigger, pickFromList } from "./filters";
import { keptEntry, outage, pendingWrites, watchAnswers, watchWrites } from "./keyed-writes";
import {
  connect,
  isLiveSocket,
  isLiveSocketUrl,
  type LiveSockets,
  untilCountSettled,
  watchLiveSockets,
} from "./live-socket-watch";
import { refuseLabelSave } from "./refused-label-write";
import { restoreRetiredBuilds, retireTheServedBuild } from "./seed";
import { navigateInApp } from "./sends";
import { expect, type Page, type Request, test, type WebSocketRoute } from "./test";
import { asUser } from "./users";

const agent: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/live-socket",
  machine_id: "live-socket-host",
  roles: [],
  session_id: "01a0e090-4848-7473-acc5-fc96e6a646d4",
  title: "Live Socket Agent",
};
const bob = { actor: { id: "bob", kind: "session" as const }, as: "agent" as const };

/** Waits until the page holds one open live socket and its event feed has started on it. */
async function untilFeedStarts(sockets: LiveSockets): Promise<void> {
  await expect.poll(() => sockets.open.size).toBe(1);
  await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
}

function replay(
  sessionID: string,
  extra: readonly Record<string, unknown>[] = []
): Record<string, unknown> {
  return {
    frames: [
      ...Array.from({ length: 40 }, (_, index) => ({
        kind: "message",
        message: {
          at: 1_000 + index,
          id: `turn-${index}`,
          parts: [
            {
              text: `Turn ${index}: ${"The live socket keeps this text. ".repeat(4)}`,
              type: "text",
            },
          ],
          role: index % 2 === 0 ? "user" : "assistant",
          streaming: false,
        },
        seq: index + 1,
        v: 1,
      })),
      ...extra,
    ],
    session_id: sessionID,
    v: 1,
  };
}

function topTurn(page: Page): Promise<{ id: string; top: number }> {
  return page.evaluate(() => {
    const thread = document.querySelector<HTMLElement>('[data-testid="agent-thread"]');
    if (thread === null) throw new Error("no agent thread");
    const edge = thread.getBoundingClientRect().top;
    for (const turn of thread.querySelectorAll<HTMLElement>("[data-message-id]")) {
      const box = turn.getBoundingClientRect();
      if (box.bottom > edge && box.top < edge + thread.clientHeight) {
        return { id: turn.dataset.messageId ?? "", top: box.top - edge };
      }
    }
    throw new Error("no agent turn is visible");
  });
}

function trackApiRequests(page: Page): Map<Request, number> {
  const pending = new Map<Request, number>();
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.startsWith("/api/")) pending.set(request, Date.now());
  });
  const settled = (request: Request) => pending.delete(request);
  page.on("requestfailed", settled);
  page.on("requestfinished", settled);
  return pending;
}

async function waitForReads(pending: Map<Request, number>): Promise<void> {
  await expect.poll(() => pending.size).toBe(0);
}

/** What a recorded read path carries in place of the issue's key, so that two pages, each
 *  reading an issue of its own, compare as lists. */
const ISSUE_PATH = "/api/v1/issues/<issue>";

/** The reads an issue's activity tab makes for itself at its first load. A window that counts
 *  what an event costs a page opens only after these have gone out, since they are the page's
 *  own lazy first reads and not the event's doing. */
const FIRST_ISSUE_READS = [`${ISSUE_PATH}/comments`, `${ISSUE_PATH}/asks`, `${ISSUE_PATH}/events`];

/** Every read the page makes of the one issue `key` names, in order, as the request's pathname
 *  with that key replaced by `<issue>`. Reads of anything else are left out: the agent list, the
 *  inbox and the reader's own state are not what a comment on this issue invalidates, so a
 *  periodic one of those landing inside one page's window and outside another's would make two
 *  equal pages count differently. The query string is dropped because it names the page's own
 *  issue's rows - an incremental event read asks for the ids it is missing - which differ
 *  between two pages by construction and would read as different reads. */
function trackIssueReads(page: Page, key: string): string[] {
  const reads: string[] = [];
  const prefix = `/api/v1/issues/${key}`;
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (pathname === prefix || pathname.startsWith(`${prefix}/`)) {
      reads.push(`${ISSUE_PATH}${pathname.slice(prefix.length)}`);
    }
  });
  return reads;
}

/** The `referenced_by_count` the page's first read of issue `key` answers, in today's page's count
 *  form (`stored_or_live`): the number the page shows until a later read answers another. Call it
 *  before the page loads the issue. */
async function firstShownCount(page: Page, key: string): Promise<number> {
  const response = await page.waitForResponse((answer) => {
    const url = new URL(answer.url());
    return (
      url.pathname === `/api/v1/issues/${key}` &&
      url.searchParams.get("referenced_by_count") === "stored_or_live"
    );
  });
  const { referenced_by_count: count } = (await response.json()) as {
    referenced_by_count: unknown;
  };
  if (typeof count !== "number") {
    throw new Error(
      `the page's first read of ${key} answered referenced_by_count ${String(count)}`
    );
  }
  return count;
}

/** How many of the `backlink_count` frames `sockets` received from the frame at `from` on the page
 *  reads its issue again for, where `shown` is the number the page shows. An issue page subscribes
 *  its issue's backlink_count view on the live socket, and Dispatch answers each subscription, a
 *  resubscription after a reconnect included, with a first frame at once, which carries the
 *  reader's stored count, and sends a notice, which carries none, each time a count of the issue is
 *  stored. The page reads the issue again on each notice, on a first frame whose count is null
 *  (none stored), and on one whose count is another number than it shows, and on no other frame
 *  (`useBacklinkCountNotice`, `web/src/features/issue/issue-page-read.ts`). A row that reads this
 *  keeps the count where it was, so the number the page shows is `shown` over the whole window. */
function countReadFrames(sockets: LiveSockets, from: number, shown: number): number {
  return sockets.backlinkCounts.filter(({ at, count }) => at >= from && count !== shown).length;
}

/** `reads` less one read of the issue itself (`ISSUE_PATH`) for each of `frames` count frames the
 *  page reads the issue for (`countReadFrames`): what the page read for anything but its count.
 *  Each of those frames must have sent its read. */
function withoutCountReads(reads: readonly string[], frames: number): string[] {
  const left = [...reads];
  for (let frame = 1; frame <= frames; frame++) {
    const at = left.indexOf(ISSUE_PATH);
    expect(at, `the page read the issue again on its count view's frame ${frame}`).not.toBe(-1);
    left.splice(at, 1);
  }
  return left;
}

/** Leaves the page in the state a counting window needs: its own first reads of the issue have
 *  gone out, and nothing it started is still in flight. */
async function untilIssueReadsSettle(
  reads: readonly string[],
  pending: Map<Request, number>
): Promise<void> {
  for (const read of FIRST_ISSUE_READS) await expect.poll(() => reads).toContain(read);
  await waitForReads(pending);
}

/** Every document the page fetched for itself, in order: its first load and every reload after
 *  it. The `load` event is not that count - Playwright's Firefox fires one for the page's initial
 *  `about:blank`, Chromium none - while a reload is a navigation request of the main frame in
 *  every engine. */
function trackDocumentLoads(page: Page): string[] {
  const loaded: string[] = [];
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      loaded.push(request.url());
    }
  });
  return loaded;
}

// SLOW(>=2s): one socket for every live view is read over three live views, so the row loads and
// draws all three in the one tab - the project's board, the session's live thread and the
// delivery timeline - and each is a page's worth of rendering the claim cannot do without.
// @webkit @firefox: the one-socket invariant, which must hold in every engine people read in.
// @pr: The live socket: one socket per tab, read over three live views at once.
test("a tab holds one live socket for every live view @webkit @firefox @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Board issue" });
  await seedDeliveryFixture();
  await setLiveSessions([agent]);
  await setAgentStreamResponder(agent.session_id, true);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sockets = watchLiveSockets(page);

    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await expect(page.getByRole("region", { name: "Todo" })).toBeVisible();
    await expect.poll(() => sockets.open.size).toBe(1);

    await navigateInApp(page, `/agents/${agent.session_id}/live`);
    await expect(page.getByTestId("agent-thread")).toBeVisible();
    await expect.poll(() => sockets.open.size).toBe(1);

    await navigateInApp(page, "/delivery?mode=list");
    await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
    await expect.poll(() => sockets.open.size).toBe(1);

    // Each view rode the one socket the page opened at its first load: the event feed, the
    // session's agent view and the delivery timeline.
    const views = () =>
      sockets.sent.flatMap((frame) => (frame.type === "subscribe" ? [frame.view] : []));
    await expect.poll(views).toContainEqual({ kind: "events" });
    await expect.poll(views).toContainEqual({ kind: "agent", session_id: agent.session_id });
    await expect.poll(views).toContainEqual(expect.objectContaining({ kind: "timeline" }));
    expect(sockets.opened).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

/** The idle a held-open request has to age through here. Every read this suite makes finishes
 *  well inside a second, while the long-lived request this row guards against is held open for
 *  tens of them, so five seconds of real idling separates the two by a factor of five either
 *  way: nothing legitimate is still open at half of it, and the request this row refuses would
 *  be open at ten times it. */
const IDLE_MS = 5_000;
/** How long a request may be open when the idle ends: half of it, as the bound above is read. */
const HELD_OPEN_MS = IDLE_MS / 2;
/** The page's own silence check interval (`SILENCE_CHECK_MS`, `web/src/api/live-socket.ts`),
 *  which is not exported. A jump of it leaves the last frame well inside the 45 s that makes the
 *  page replace a silent socket (`LIVE_SOCKET_SILENT_MS`), so the check runs on a socket it
 *  keeps - the cycle this row covers - rather than opening a new one. */
const SILENCE_CHECK_MS = 15_000;

// Five seconds of real idling: a page that holds a request open shows it here and nowhere else.
// It runs in every engine of this spec's projects, since what it proves - that the live socket
// replaced the long-lived request - is each engine's own connection behaviour. The idle covers
// the cycle of the socket that took the long-lived request's place: the page's own silence
// check, the one part of that cycle that opens anything, is fired on each page's clock rather
// than waited out, while the server's heartbeat (15 s, `defaultStreamHeartbeat`) holds no
// request open on the page and so needs no real time of the row's.
// SLOW(>=2s): real idling is the measurement. The ages below are read in this process, in real
// wall time, and a connection Dispatch holds open ages whatever the page's timers believe, so no
// page clock can stand in for the idle itself.
test("no request to Dispatch stays open while the page idles", async ({ browser }) => {
  // The 5 s idle and three page loads are all this row spends.
  test.setTimeout(40_000);
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Board issue" });
  await seedDeliveryFixture();
  await setLiveSessions([agent]);
  await setAgentStreamResponder(agent.session_id, true);

  const alice = await asUser(browser, "alice");
  try {
    const board = await alice.newPage();
    const live = await alice.newPage();
    const delivery = await alice.newPage();
    const pages = [board, live, delivery];
    // Each page's timers are its own, and the silence check below is fired on them.
    for (const page of pages) await page.clock.install();
    const pending = pages.map(trackApiRequests);
    const sockets = pages.map(watchLiveSockets);

    await board.goto("/projects/CORE");
    await board.getByRole("button", { name: "Board" }).click();
    await expect(board.getByRole("region", { name: "Todo" })).toBeVisible();
    await live.goto(`/agents/${agent.session_id}/live`);
    await expect(live.getByTestId("agent-thread")).toBeVisible();
    await delivery.goto("/delivery?mode=list");
    await expect(delivery.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
    // Each page's live views ride its socket, so the idle below holds them open; a page whose
    // socket had not opened would idle with nothing to hold.
    for (const pageSockets of sockets) await untilFeedStarts(pageSockets);
    await Promise.all(pending.map(waitForReads));

    // The idle itself: five seconds of real time with every page's socket open. A request a page
    // holds open ages on the wall clock whatever that page's timers believe, so no clock jump
    // can stand in for this window - it is the measurement this row is.
    await board.waitForTimeout(IDLE_MS);
    for (const page of pages) await page.clock.fastForward(SILENCE_CHECK_MS);
    // Whatever the checks started - the sign-in check that jump also fires among them - is a read
    // like any other, so a second of real time is more than it takes, and a read still open after
    // the bound below is the request this row refuses and nothing else.
    await board.waitForTimeout(1_000);
    const old = pending.flatMap((requests) =>
      [...requests.entries()]
        .filter(([, started]) => Date.now() - started > HELD_OPEN_MS)
        .map(([request]) => request.url())
    );
    expect(old).toEqual([]);
  } finally {
    await alice.close();
  }
});

// The page rotates before it has seen any event, so its event feed resumes from the sign-in
// check's head: the change committed while the next socket waits arrives on it, and the
// rotation costs no read of the issue beyond what that change costs a page with no rotation
// (the control). Reads of the issue are what the title claims and all this row counts; a
// request to any other route is outside both.
// Each window counts that page's reads of its own issue, by path, because a count of every
// `/api/` request counted two different things: in CI job 127925489549 the control's window held
// its tab's lazy first reads of `/comments` and `/asks?state=all` and a periodic
// `/api/v1/agents`, which no comment event invalidates, while the rotating page had made those
// reads long before its own window opened - 5 reads against 4, and job 127873213156 counted 6
// against 4 the same way. So both windows now open only once that page's own first reads have
// gone out and settled, and the two lists are compared read for read.
// SLOW(>=2s): the two quiet windows below, one on the control page and one on the rotating
// page, are what "no extra read of the issue" is counted over. A count of what a page did not
// do over a window is that window's own real time, and the two must stay equal for the counts
// to compare.
// Both tags in the title are what select this row: `@phone` puts it in `iphone`, and `@firefox`
// in `firefox`, which takes rows by title tag rather than by file name since
// cybermonklabs/legion#2866. The two occurrences this change fixes were seen in exactly those
// two projects, so the row must keep both.
test("a rotation loses no event and makes no extra read of the issue @phone @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const baselineIssue = await createIssue({ project: "CORE", title: "Comment request control" });
  // Each page loads an issue whose count is stored already, with the count work its setup left
  // done, so its count view's first frame, on the first socket and on the reopened one, carries
  // the number the page shows, and the page reads nothing for it, and no leftover mark sends a
  // notice into a window; no comment here cites the issue, so that number stays where it is.
  await untilCountSettled(baselineIssue.key);

  const alice = await asUser(browser, "alice");
  try {
    const control = await alice.newPage();
    const controlPending = trackApiRequests(control);
    const controlReads = trackIssueReads(control, baselineIssue.key);
    const controlSockets = watchLiveSockets(control);
    const controlSocket = control.waitForEvent("websocket", isLiveSocket);
    const controlShown = firstShownCount(control, baselineIssue.key);
    await control.goto(`/issues/${baselineIssue.key}/activity`);
    await expect(control.getByText("Comment request control", { exact: true })).toBeVisible();
    await controlSocket;
    // The rotating page's window opens long after its first reads; this leaves the control page
    // in that same state, so that neither window holds a read the page would have made anyway.
    await untilIssueReadsSettle(controlReads, controlPending);

    const controlWindow = controlReads.length;
    const controlFramesAt = controlSockets.received.length;
    const controlComment = await createComment(
      baselineIssue.key,
      { body: "Control comment request count" },
      bob
    );
    await expect(
      control.locator(`a[href="/issues/${baselineIssue.key}/comments/${controlComment.id}"]`)
    ).toBeVisible();
    // A read an event invalidates goes out in the frame after that event, so a window that
    // starts once the comment's link is on screen is a settle rather than a guess.
    await control.waitForTimeout(1_500);
    // The comment's own count, once the worker stores it, is a notice the page reads the issue
    // for, which the rotating window counts apart as well.
    const expectedReads = withoutCountReads(
      controlReads.slice(controlWindow),
      countReadFrames(controlSockets, controlFramesAt, await controlShown)
    ).sort();
    await control.close();

    const issue = await createIssue({ project: "CORE", title: "Rotation target" });
    await untilCountSettled(issue.key);
    const page = await alice.newPage();
    const pending = trackApiRequests(page);
    const reads = trackIssueReads(page, issue.key);
    const sockets = watchLiveSockets(page);
    let holdReconnect = false;
    let held: WebSocketRoute | undefined;
    const reconnectReleased = Promise.withResolvers<void>();
    await page.routeWebSocket(isLiveSocketUrl, async (route) => {
      if (holdReconnect) {
        held = route;
        await reconnectReleased.promise;
        connect(route);
        return;
      }
      connect(route);
    });
    const first = page.waitForEvent("websocket", isLiveSocket);
    const shown = firstShownCount(page, issue.key);
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(page.getByText("Rotation target", { exact: true })).toBeVisible();
    await expect(page.getByRole("tab", { name: "Activity" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await first;
    await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
    await untilIssueReadsSettle(reads, pending);

    expect(sockets.received).not.toContain("event");
    holdReconnect = true;
    await rotateLiveSockets();
    await expect.poll(() => held !== undefined).toBe(true);
    const comment = await createComment(issue.key, { body: "Committed while rotation waits" }, bob);
    await expect(page.getByTestId("connection-pill")).toHaveCount(0);

    if (held === undefined) throw new Error("the reopened live socket was not held");
    const rotationWindow = reads.length;
    const rotationFramesAt = sockets.received.length;
    reconnectReleased.resolve();
    await expect.poll(() => sockets.received).toContain("event");
    await expect(
      page.locator(`a[href="/issues/${issue.key}/comments/${comment.id}"]`)
    ).toBeVisible();
    await expect(page.getByTestId("connection-pill")).toHaveCount(0);
    // The control's window, to the millisecond: the two lists are of equal quiet.
    await page.waitForTimeout(1_500);
    // Read for read, sorted, so a failure names the read that differs rather than a count. The
    // reopened socket subscribes the count view again, whose first frame carries the count the page
    // shows, so the page reads nothing for it; the comment's count is in that frame, where the
    // worker stored it while the socket waited, or in a notice the page reads the issue for, as the
    // control's was. Those reads are the count's, so each window leaves them out and counts what
    // else the page read.
    expect(
      withoutCountReads(
        reads.slice(rotationWindow),
        countReadFrames(sockets, rotationFramesAt, await shown)
      ).sort()
    ).toEqual(expectedReads);
  } finally {
    await alice.close();
  }
});

async function expectRetirementNotice(page: Page, sockets: LiveSockets) {
  // The rotation opens the page's next socket, which Dispatch now closes with 4002.
  await rotateLiveSockets();
  const notice = page.getByRole("status", { name: "A new version is available" });
  await expect(notice).toBeVisible();
  // Longer than the first reconnect's 2 s spread, in which a page that missed the code reopens.
  await page.waitForTimeout(3_000);
  expect(sockets.opened, "the retired page opened no further live socket").toHaveLength(2);
  expect(sockets.open.size).toBe(0);
  await expect(page.getByTestId("connection-pill")).toHaveCount(0);
  return notice;
}

// A page of a build Dispatch has retired is closed with 4002 on its next socket and stops there:
// no reconnect, no connection pill, and the notice offers Reload. The socket is the browser's own,
// with no route in front of it, since what this row reads is the events each engine fires when
// the server closes a socket right after its handshake: an `error` before the `close` would hand
// the page no close code, and it would reconnect on its backoff, each socket closed with 4002 in
// turn. The page here is visible, so it offers Reload rather than reloading. The page's first
// socket opening and starting its feed is also what reads that no earlier row left the build
// retired: the next reset puts back what this row's retire changed, wherever this row stopped
// (`retireTheServedBuild`, e2e/seed.ts).
// SLOW(>=2s): after the notice, three seconds of real time outlast the first reconnect's spread
// (`RECONNECT_SPREAD_MS`, 2 s), in which a page that missed the close code would open another.
test("a page whose build Dispatch retired stops its live socket and offers Reload @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Retired build" });

  const alice = await asUser(browser, "alice");
  let retired = false;
  try {
    const page = await alice.newPage();
    const sockets = watchLiveSockets(page);
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(page.getByText("Retired build", { exact: true })).toBeVisible();
    await untilFeedStarts(sockets);
    expect(
      new URL(sockets.opened[0]?.url() ?? "http://none").searchParams.get("web_build")
    ).toMatch(/^\/assets\/index-[^/]+\.js$/);

    retired = true;
    expect(await retireTheServedBuild(), "the builds this stack's live processes serve").toBe(1);
    await expectRetirementNotice(page, sockets);
  } finally {
    if (retired) await restoreRetiredBuilds();
    await alice.close();
  }
});

// @webkit: Each engine keeps a tab's storage across a reload and asks before it unloads its own way.
// SLOW(>=2s): Two Conversation loads and the real quiet window after the notice, which outlasts
// the socket's first reconnect spread.
test("a page of a retired build keeps its refused write, its kept write and its typed draft through Reload @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Work to keep" });
  const closing = await createIssue({ project: "CORE", title: "Closed under a save" });
  const conversation = `/issues/${issue.key}/conversation`;
  const composer = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("textbox", { name: "Comment" });
  const draft = "A comment the retired tab kept";
  const sockets = watchLiveSockets(page);
  const loaded = trackDocumentLoads(page);
  await page.goto(conversation);
  await expect(composer).toBeVisible();
  await untilFeedStarts(sockets);
  const { refusedKey, refusedName } = await refuseLabelSave(page, closing);
  let refusedResends = 0;
  page.on("request", (request) => {
    if (request.headers()["idempotency-key"] === refusedKey) refusedResends += 1;
  });

  const path = `/api/v1/issues/${issue.key}`;
  const status = "todo";
  const statusTrigger = listTrigger(page.getByTestId("issue-header"), "Status");
  const writes = watchWrites(page, "PATCH", path);
  const answers = watchAnswers(page, "PATCH", path);
  const network = await outage(page, `**${path}`, "PATCH");
  await navigateInApp(page, conversation);
  await pickFromList(statusTrigger, "Todo");
  await expect
    .poll(() => writes.length, "the status change attempted a request")
    .toBeGreaterThan(0);
  const attempt = writes[0];
  if (attempt?.key === undefined) throw new Error("The status change sent no key");
  const statusKey = attempt.key;
  const keptName = `dispatch.write:${statusKey}`;
  expect(attempt.input).toMatchObject({ status });
  await composer.fill(draft);

  let retired = true;
  try {
    expect(await retireTheServedBuild(), "the builds this stack's live processes serve").toBe(1);
    const notice = await expectRetirementNotice(page, sockets);
    expect(await keptEntry(page, keptName)).toMatchObject({
      key: statusKey,
      request: { body: expect.objectContaining({ status }), method: "PATCH", path },
      state: { status: "sending" },
    });
    expect(answers).toEqual([]);
    expect((await getIssue(issue.key)).status).toBe(issue.status);
    // The docked composer keeps its draft in the tab's `away` store on pagehide, not on input.
    await expect(composer).toHaveValue(draft);

    await restoreRetiredBuilds();
    retired = false;
    // The old document must never send a status change Dispatch can receive.
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) network.end();
    });
    const prompts: string[] = [];
    page.on("dialog", (dialog) => {
      prompts.push(dialog.type());
      void dialog.accept();
    });
    await Promise.all([
      page.waitForEvent("load"),
      notice.getByRole("button", { exact: true, name: "Reload" }).click(),
    ]);
    expect(prompts).toEqual(["beforeunload"]);

    const refusal = pendingWrites(page)
      .getByRole("listitem")
      .filter({ hasText: `Not saved: Labels of ${closing.key}` });
    await expect(refusal.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(refusal.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
    expect(await keptEntry(page, refusedName)).toMatchObject({
      key: refusedKey,
      state: { refusal: { code: "ISSUE_CLOSED", kind: "api", status: 409 }, status: "refused" },
    });
    await expect
      .poll(() => answers, "Dispatch made the status change under the original key")
      .toEqual([expect.objectContaining({ key: statusKey, replayed: undefined, status: 200 })]);
    expect(writes.length).toBeGreaterThan(1);
    for (const write of writes) expect(write).toEqual(attempt);
    expect(
      (await getIssueEvents(issue.key)).filter(
        (event) => event.type === "issue.updated" && event.payload.status === status
      )
    ).toHaveLength(1);
    await expect(statusTrigger).toHaveAccessibleName("Status Todo");
    await expect(composer).toHaveValue(draft);
    await expect
      .poll(() => sockets.received.filter((type) => type === "events_start").length)
      .toBe(2);
    await expect(notice).toHaveCount(0);
    expect(refusedResends, "nothing was sent under the refused write's key again").toBe(0);
    expect(loaded).toHaveLength(2);
  } finally {
    if (retired) await restoreRetiredBuilds();
  }
});

// SLOW(>=2s): a cold load in WebKit and in Firefox with the page's first live socket held open
// through it, which each engine then has to replay the missed change on.
// @pr: The live socket: a change committed while the page loads has to be replayed, with no reload.
test("a change committed while the page loads is shown without a reload @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Before the page load" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pending = trackApiRequests(page);
    let held: WebSocketRoute | undefined;
    const firstSocketReleased = Promise.withResolvers<void>();
    const loaded = trackDocumentLoads(page);
    await page.routeWebSocket(isLiveSocketUrl, async (route) => {
      held = route;
      await firstSocketReleased.promise;
      connect(route);
    });

    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Before the page load", { exact: true })).toBeVisible();
    await expect.poll(() => held !== undefined).toBe(true);
    await waitForReads(pending);

    await patchIssue(issue.key, { title: "Committed during the page load" }, bob);
    if (held === undefined) throw new Error("the first live socket was not held");
    const opened = page.waitForEvent("websocket", isLiveSocket);
    firstSocketReleased.resolve();
    await opened;

    await expect(page.getByText("Committed during the page load", { exact: true })).toBeVisible({
      timeout: 5_000,
    });
    expect(loaded).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

test("a first live socket opening without a change makes no API request but its count frames' issue reads", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Quiet page load" });
  // The issue's count is stored before the load, with the count work its setup left done, so the
  // count view's first frame carries the number the page shows, and the page reads nothing for
  // it, and no leftover mark sends a notice during the load.
  await untilCountSettled(issue.key);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pending = trackApiRequests(page);
    const sockets = watchLiveSockets(page);
    let held: WebSocketRoute | undefined;
    const firstSocketReleased = Promise.withResolvers<void>();
    await page.routeWebSocket(isLiveSocketUrl, async (route) => {
      held = route;
      await firstSocketReleased.promise;
      connect(route);
    });
    const requestsAfterOpen: string[] = [];
    let countRequests = false;
    page.on("request", (request) => {
      if (countRequests && new URL(request.url()).pathname.startsWith("/api/")) {
        requestsAfterOpen.push(request.url());
      }
    });

    const shownAtLoad = firstShownCount(page, issue.key);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Quiet page load", { exact: true })).toBeVisible();
    await expect.poll(() => held !== undefined).toBe(true);
    await waitForReads(pending);
    if (held === undefined) throw new Error("the first live socket was not held");
    const framesAtOpen = sockets.received.length;
    countRequests = true;
    firstSocketReleased.resolve();
    // The socket opened and the feed started on it, so the quiet below is the open's own.
    await untilFeedStarts(sockets);
    // One second of real quiet. A read the open itself causes goes out in the same tick as the
    // `events_start` awaited above, so this window is many frames past it. The page's clock
    // cannot stand in for it: a jump long enough to be worth making also fires the shell's own
    // credential poll (15 s, `features/credentials/pending.ts`), a read on a cadence of its own
    // that this row does not count.
    await page.waitForTimeout(1_000);
    // The open subscribes the issue's count view, whose first frame Dispatch sends at once with
    // the stored count the page shows, so the page reads nothing for it; each count the worker
    // stores of the issue after it sends a notice, on which the page reads the issue again, in
    // today's page's count form. It makes no other request.
    const shown = await shownAtLoad;
    const [firstFrame] = sockets.backlinkCounts.filter(({ at }) => at >= framesAtOpen);
    expect(firstFrame?.count, "the count view's first frame carries the count the page shows").toBe(
      shown
    );
    expect(
      requestsAfterOpen.map((url) => new URL(url)).map((url) => url.pathname + url.search)
    ).toEqual(
      Array.from(
        { length: countReadFrames(sockets, framesAtOpen, shown) },
        () => `/api/v1/issues/${issue.key}?referenced_by_count=stored_or_live`
      )
    );
  } finally {
    await alice.close();
  }
});

// @pr: The live socket: a rotation the server makes the page spend must leave the agent's live view where it was.
test("an agent live view survives a rotation in place @pr", async ({ browser }) => {
  await setLiveSessions([agent]);
  await publishAgentStreamFrame(agent.session_id, replay(agent.session_id), "replay");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sockets = watchLiveSockets(page);
    await page.goto(`/agents/${agent.session_id}/live`);
    await expect(page.getByText("Turn 39:", { exact: false })).toBeVisible();

    const beforeFrame = {
      kind: "message",
      message: {
        at: 2_000,
        id: "before-rotation",
        parts: [{ text: "Before the rotation", type: "text" }],
        role: "assistant",
        streaming: false,
      },
      seq: 41,
      v: 1,
    };
    await publishAgentStreamFrame(agent.session_id, beforeFrame);
    await expect(page.getByText("Before the rotation", { exact: true })).toBeVisible();
    await page.getByText("Turn 12:", { exact: false }).evaluate((element) => {
      element.scrollIntoView({ block: "start" });
    });
    const before = await topTurn(page);

    await publishAgentStreamFrame(
      agent.session_id,
      replay(agent.session_id, [beforeFrame]),
      "replay"
    );
    await rotateLiveSockets();
    await expect.poll(() => sockets.open.size).toBe(1);
    await expect
      .poll(
        () =>
          sockets.sent.filter((frame) => frame.type === "subscribe" && frame.view.kind === "agent")
            .length
      )
      .toBe(2);

    await publishAgentStreamFrame(agent.session_id, {
      kind: "message",
      message: {
        at: 3_000,
        id: "after-rotation",
        parts: [{ text: "After the rotation", type: "text" }],
        role: "assistant",
        streaming: false,
      },
      seq: 42,
      v: 1,
    });
    await expect(page.getByText("After the rotation", { exact: true })).toBeVisible();
    await expect(page.getByText("Before the rotation", { exact: true })).toBeVisible();
    const after = await topTurn(page);
    expect(after.id).toBe(before.id);
    expect(Math.abs(after.top - before.top)).toBeLessThanOrEqual(1);
  } finally {
    await alice.close();
  }
});
