/** @stack real the `/ws/live` socket's own behaviour */
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  DISPATCH_WEB_BUILD_HEADER,
  LIVE_SOCKET_WEB_BUILD_PARAM,
} from "@legion/contracts/dispatch-api-limits";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  disconnectLiveSockets,
  e2eAgentToken,
  editArtifact,
  getDashboardBuilds,
  getIssue,
  getIssueEvents,
  patchIssue,
  publishAgentStreamFrame,
  rotateLiveSockets,
  setAgentStreamResponder,
} from "./api";
import { seedDeliveryFixture } from "./delivery-seed";
import { listTrigger, pickFromList } from "./filters";
import { entryChunkOf, webDistOf } from "./harness-processes";
import { keptEntry, outage, pendingWrites, watchAnswers, watchWrites } from "./keyed-writes";
import {
  ensureLegacyPre6421WebDist,
  LEGACY_PRE_6421_COMMIT,
  routeLegacyDist,
} from "./legacy-web-dist";
import {
  connect,
  isLiveSocket,
  isLiveSocketUrl,
  type LiveSocketHandshakes,
  type LiveSockets,
  probeLiveSocketUpgrade,
  untilCountSettled,
  watchLiveSocketHandshakes,
  watchLiveSockets,
} from "./live-socket-watch";
import { refuseLabelSave } from "./refused-label-write";
import { restoreRetiredBuilds, retireTheServedBuild } from "./seed";
import { navigateInApp } from "./sends";
import { expect, type Page, type Request, test, type WebSocketRoute } from "./test";
import { loadsDocument } from "./traffic";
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
    if (loadsDocument(page, request)) {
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

function trackApiBuilds(page: Page): { readonly path: string; readonly webBuild: string | null }[] {
  const builds: { readonly path: string; readonly webBuild: string | null }[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/")) return;
    builds.push({
      path: `${request.method()} ${url.pathname}`,
      webBuild: request.headers()[DISPATCH_WEB_BUILD_HEADER.toLowerCase()] ?? null,
    });
  });
  return builds;
}

async function loadedModuleScripts(page: Page): Promise<string[]> {
  return await page.evaluate(() =>
    Array.from(
      document.querySelectorAll<HTMLScriptElement>('script[type="module"][src]'),
      (element) => new URL(element.src, location.href).pathname
    )
  );
}

async function expectFeedStartsWithBuild(
  sockets: LiveSockets,
  handshakes: LiveSocketHandshakes,
  expectedStarts: number
): Promise<void> {
  await expect
    .poll(() => {
      for (let i = 0; i < handshakes.attempts.length; i += 1) {
        const attempt = handshakes.attempts[i];
        if (attempt === undefined) continue;
        const build = new URL(attempt.url).searchParams.get(LIVE_SOCKET_WEB_BUILD_PARAM);
        if (!build) {
          throw new Error(
            `live socket upgrade #${i + 1} (${attempt.url}) carried no ${LIVE_SOCKET_WEB_BUILD_PARAM} (status ${attempt.status ?? "pending"})`
          );
        }
      }
      return sockets.received.filter((type) => type === "events_start").length;
    })
    .toBeGreaterThanOrEqual(expectedStarts);
  await expect.poll(() => sockets.open.size).toBe(1);
}

test.describe("page names its build", () => {
  test("a newly loaded signed-in page names its build on every request", async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Build header attribution" });
    await createComment(issue.key, { body: "Seeded comment for build header check" }, bob);

    const bearerResponse = await fetch(`${baseUrl}/api/v1/projects`, {
      headers: { Authorization: `Bearer ${e2eAgentToken}` },
    });
    expect(bearerResponse.status, "a bearer caller with no build is served").toBe(200);

    const currentEntry = entryChunkOf(webDistOf("a"));
    const builds = await getDashboardBuilds();
    expect(builds.serving).toBe(currentEntry);
    expect(builds.live).toContain(currentEntry);

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const pending = trackApiRequests(page);
      const apiRequests = trackApiBuilds(page);

      await page.goto(`/issues/${issue.key}/conversation`);
      await expect(
        page.getByText("Seeded comment for build header check", { exact: true })
      ).toBeVisible();
      await waitForReads(pending);

      const scripts = await loadedModuleScripts(page);
      expect(scripts).toContain(currentEntry);
      expect(
        apiRequests.length,
        "UNKNOWN: the signed-in page made no /api/ request to check Dispatch-Web-Build on"
      ).toBeGreaterThan(0);
      const missing = apiRequests.filter((entry) => !entry.webBuild);
      expect(
        missing.length,
        `${missing.length} of ${apiRequests.length} /api/ requests carried no ${DISPATCH_WEB_BUILD_HEADER}`
      ).toBe(0);
      const mismatched = apiRequests.filter((entry) => entry.webBuild !== currentEntry);
      expect(
        mismatched,
        `every /api/ request must carry ${DISPATCH_WEB_BUILD_HEADER}=${currentEntry}`
      ).toEqual([]);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): opens the initial live socket and drives two real reconnects (4001 rotation and
  // 1012 disconnect spread), verifying every upgrade carries the page's entry chunk.
  test("a newly loaded signed-in page names its build on its live socket and on every reconnect", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Live socket build attribution" });

    expect(
      (
        await probeLiveSocketUpgrade(new URL("/ws/live", baseUrl), {
          Authorization: `Bearer ${e2eAgentToken}`,
        })
      ).status,
      "a bearer caller opening /ws/live with no build is served (HTTP 101)"
    ).toBe(101);

    const currentEntry = entryChunkOf(webDistOf("a"));
    const builds = await getDashboardBuilds();
    expect(builds.serving).toBe(currentEntry);
    expect(builds.live).toContain(currentEntry);

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const handshakes = await watchLiveSocketHandshakes(page);
      try {
        const sockets = watchLiveSockets(page);

        await page.goto(`/issues/${issue.key}/activity`);
        await expect(
          page.getByText("Live socket build attribution", { exact: true })
        ).toBeVisible();
        await expectFeedStartsWithBuild(sockets, handshakes, 1);
        expect(await loadedModuleScripts(page)).toContain(currentEntry);

        await rotateLiveSockets();
        await expectFeedStartsWithBuild(sockets, handshakes, 2);

        await disconnectLiveSockets();
        await expectFeedStartsWithBuild(sockets, handshakes, 3);

        expect(
          sockets.opened.length,
          "UNKNOWN: expected the initial live socket and at least two reconnects"
        ).toBeGreaterThanOrEqual(3);
        const seenBuilds = sockets.opened.map((socket) =>
          new URL(socket.url()).searchParams.get(LIVE_SOCKET_WEB_BUILD_PARAM)
        );
        expect(
          seenBuilds,
          `every live socket upgrade must name ${LIVE_SOCKET_WEB_BUILD_PARAM}=${currentEntry}`
        ).toEqual(Array(sockets.opened.length).fill(currentEntry));
      } finally {
        await handshakes.stop();
      }
    } finally {
      await alice.close();
    }
  });
  test("a page that loads no entry chunk names a build the cutover admits", async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "No-entry fallback build" });

    const distDir = webDistOf("a");
    const currentEntry = entryChunkOf(distDir);
    const indexHtml = readFileSync(join(distDir, "index.html"), "utf8");
    // Import the original URL so lazy chunks share its module and React instance.
    // An inline bootstrap leaves no script[src] for runningBuild() to discover.
    const bootstrap = `import ${JSON.stringify(currentEntry)};`;
    const rewrittenHtml = indexHtml.replace(
      `<script type="module" crossorigin src="${currentEntry}"></script>`,
      `<script type="module">${bootstrap}</script>`
    );
    expect(
      rewrittenHtml,
      "the routed HTML replaced the entry script with an inline import"
    ).not.toBe(indexHtml);

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const origin = new URL(baseUrl).origin;
      // Fulfilled HTML has no network address space. Grant only this context's loopback origin.
      if (browser.browserType().name() === "chromium") {
        await alice.grantPermissions(["local-network-access"], { origin });
      }
      await page.route("**/*", async (route) => {
        const request = route.request();
        const url = new URL(request.url());
        if (url.origin !== origin) {
          await route.continue();
          return;
        }
        if (
          loadsDocument(page, request) &&
          !url.pathname.startsWith("/api/") &&
          !url.pathname.startsWith("/auth/") &&
          !url.pathname.startsWith("/ws/")
        ) {
          await route.fulfill({
            body: rewrittenHtml,
            contentType: "text/html; charset=utf-8",
            status: 200,
          });
          return;
        }
        await route.continue();
      });

      const pending = trackApiRequests(page);
      const sockets = watchLiveSockets(page);
      const apiBuilds = trackApiBuilds(page);

      await page.goto(`/issues/${issue.key}/activity`);
      await expect(page.getByText("No-entry fallback build", { exact: true })).toBeVisible();
      await untilFeedStarts(sockets);
      await waitForReads(pending);

      const scripts = await loadedModuleScripts(page);
      expect(scripts).toEqual([]);

      const socketBuild = new URL(sockets.opened[0]?.url() ?? "http://none").searchParams.get(
        LIVE_SOCKET_WEB_BUILD_PARAM
      );
      expect(socketBuild, "the live socket named a nonempty fallback build").toBeTruthy();
      expect(socketBuild).not.toMatch(DASHBOARD_ENTRY_CHUNK_PATTERN);
      expect(
        apiBuilds.length,
        "UNKNOWN: the no-entry page made no /api/ request to verify fallback build headers"
      ).toBeGreaterThan(0);
      expect(apiBuilds.filter((entry) => entry.webBuild !== socketBuild)).toEqual([]);
    } finally {
      await alice.close();
    }
  });
});

// SLOW(>=2s): provisions (when uncached) and serves the pinned historical web bundle, primes a real
// question-map read, advances through the 120 s refusal window, and verifies unsent work and zero
// automatic reloads or post-refusal question-map reads.
test("old bundle keeps unsent work when its upgrade is refused", async ({
  context: alice,
}, testInfo) => {
  // Covers a cold historical SPA build on a shallow checkout when DISPATCH_E2E_LEGACY_WEB_DIST is
  // unset; a warm cache or explicit DISPATCH_E2E_LEGACY_WEB_DIST finishes in seconds.
  test.setTimeout(300_000);

  // Playwright closes its context when the row times out or is cancelled.
  // Use that same cancellation to stop provisioning, including the builder's descendants.
  const provisioning = new AbortController();
  const cancelProvisioning = () =>
    provisioning.abort(new Error("The browser row ended during legacy web provisioning"));
  alice.once("close", cancelProvisioning);
  const legacy = await ensureLegacyPre6421WebDist(provisioning.signal).finally(() =>
    alice.off("close", cancelProvisioning)
  );
  const currentEntry = entryChunkOf(webDistOf("a"));
  expect(legacy.dist.entry).not.toBe(currentEntry);
  const expectedEntrySha256 = legacy.dist.files.get(legacy.dist.entry);
  expect(expectedEntrySha256, "the legacy dist lists its entry chunk hash").toBeTruthy();

  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture("ask").markdown,
    title: "Legacy bundle refusal target",
  });
  await expect
    .poll(
      async () =>
        ((await getIssue(issue.key)).open_asks ?? []).filter((ask) => ask.block_id !== null).length,
      { message: "the issue's question block settles before the legacy page loads" }
    )
    .toBe(1);
  await createComment(issue.key, { body: "Initial comment citing #ask-1 before refusal." }, bob);

  const page = await alice.newPage();
  try {
    const handshakes = await watchLiveSocketHandshakes(page);
    try {
      const sockets = watchLiveSockets(page);
      const loaded = trackDocumentLoads(page);
      const pending = trackApiRequests(page);
      const questionMapReads: string[] = [];
      let loadedEntrySha256: string | undefined;

      page.on("request", (request) => {
        const url = new URL(request.url());
        if (request.method() === "GET" && url.pathname === "/api/v1/references/questions") {
          questionMapReads.push(url.search);
        }
      });
      page.on("response", (response) => {
        const url = new URL(response.url());
        if (url.pathname !== legacy.dist.entry || response.status() !== 200) return;
        void response
          .body()
          .then((body) => {
            loadedEntrySha256 = createHash("sha256").update(body).digest("hex");
          })
          .catch(() => undefined);
      });
      const routed = await routeLegacyDist(page, legacy.dist, new URL(baseUrl).origin);
      await page.clock.install();
      await page.goto(`/issues/${issue.key}/conversation`);

      const composer = page
        .getByRole("form", { name: "Comment composer" })
        .getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeVisible();
      await expect(page.getByText("Initial comment citing", { exact: false })).toBeVisible();
      await expect
        .poll(
          () => questionMapReads.length,
          "the legacy page primed at least one real GET /api/v1/references/questions read"
        )
        .toBeGreaterThan(0);
      await waitForReads(pending);

      // The browser ran unmodified HTML and entry chunk bytes from before build attribution.
      expect(await loadedModuleScripts(page)).toEqual([legacy.dist.entry]);
      expect(routed.navigationCount).toBe(1);
      await expect.poll(() => loadedEntrySha256).toBe(expectedEntrySha256);

      // Real HTTP 400 refusal observed directly over Chromium CDP (no 101, no 4002, no fake socket).
      await expect
        .poll(
          () => handshakes.attempts.find((attempt) => attempt.status !== undefined)?.status,
          "the legacy page's live socket upgrade received an HTTP status"
        )
        .not.toBeUndefined();
      expect(
        handshakes.attempts.find((attempt) => attempt.status !== undefined)?.status,
        "Dispatch refused the historical bundle's first answered live socket upgrade"
      ).toBe(400);
      await expect
        .poll(
          () =>
            handshakes.attempts.filter((attempt) => attempt.status === 400 && attempt.closed)
              .length,
          "Dispatch refused the historical bundle's /ws/live upgrade with HTTP 400"
        )
        .toBeGreaterThan(0);
      expect(handshakes.attempts.every((attempt) => attempt.status !== 101)).toBe(true);
      expect(
        handshakes.attempts.every(
          (attempt) => !new URL(attempt.url).searchParams.has(LIVE_SOCKET_WEB_BUILD_PARAM)
        )
      ).toBe(true);
      expect(sockets.received).toEqual([]);

      // Type unsent work into both the comment composer AND the genuinely unpersisted Create issue
      // dialog (Title and Spec stay in React state alone, so any automatic reload loses them).
      const commentDraft = "Unsent comment draft kept after HTTP 400 refusal";
      const dialogTitle = "Unsent create-issue title lost on any automatic reload";
      const dialogSpec = "Unsent create-issue spec lost on any automatic reload";
      await composer.fill(commentDraft);
      await expect(composer).toHaveValue(commentDraft);
      await composer.blur();
      await page.locator("body").focus();
      await page.keyboard.press("c");

      const dialog = page.getByRole("dialog", { name: "Create issue" });
      await expect(dialog).toBeVisible();
      const titleInput = dialog.getByRole("textbox", { name: "Title" });
      const specInput = dialog.getByRole("textbox", { name: "Spec (optional)" });
      await titleInput.fill(dialogTitle);
      await specInput.fill(dialogSpec);
      await waitForReads(pending);

      const questionMapsBeforeWindow = questionMapReads.length;
      expect(loaded).toHaveLength(1);

      // Later writer events that would trigger a question-map refresh if live updates ran or the
      // page reloaded.
      await createComment(
        issue.key,
        { body: "Later writer comment after refusal mentioning #ask-1." },
        bob
      );
      await editArtifact(
        issue.primary_artifact_id,
        { ops: [{ after: "end", markdown: "Later spec edit after refusal.\n", op: "insert" }] },
        bob
      );

      // The pinned historical bundle's stuck threshold is 120 s, independent of this tree's timers.
      // Advance in steps so its reconnect attempts and existing connection pill's timer run normally.
      const legacyStuckMs = 120_000;
      const stepMs = 15_000;
      for (let elapsed = 0; elapsed < legacyStuckMs + stepMs; elapsed += stepMs) {
        await page.clock.fastForward(stepMs);
        await page.clock.runFor(1);
      }

      // Both unpersisted dialog fields and the comment composer draft survive the full 120 s window.
      await expect(
        dialog,
        "unsent Create issue dialog survived without an automatic reload"
      ).toBeVisible();
      await expect(titleInput, "unsent Create issue title survived").toHaveValue(dialogTitle);
      await expect(specInput, "unsent Create issue spec survived").toHaveValue(dialogSpec);
      await dialog.getByRole("button", { exact: true, name: "Cancel" }).click();
      await expect(dialog).toHaveCount(0);
      await expect(composer, "unsent comment draft survived").toHaveValue(commentDraft);

      const pill = page.getByTestId("connection-pill");
      await expect(pill).toBeVisible();
      await expect(pill).toContainText("Live updates are not reaching this page");
      await expect(pill.getByRole("button", { exact: true, name: "Reload" })).toBeVisible();
      await expect(page.getByRole("status", { name: "A new version is available" })).toHaveCount(0);
      expect(loaded, "the old bundle did not reload automatically").toHaveLength(1);
      expect(
        questionMapReads.slice(questionMapsBeforeWindow),
        "no question-map GET ran after refusal or after the later writer events"
      ).toEqual([]);
      expect(handshakes.attempts.every((attempt) => attempt.status !== 101)).toBe(true);
      expect(sockets.received).toEqual([]);

      // Known-refused handshake control: the exact URL the browser attempted answers 400
      // WEB_BUILD_REQUIRED under the same signed-in cookie.
      const firstAttemptUrl = handshakes.attempts[0]?.url;
      expect(firstAttemptUrl, "at least one /ws/live upgrade URL was captured").toBeTruthy();
      const probeUrl = new URL(firstAttemptUrl ?? "ws://none/ws/live");
      probeUrl.protocol = probeUrl.protocol === "wss:" ? "https:" : "http:";
      const refusalResponse = await alice.request.get(probeUrl.href);
      expect(refusalResponse.status()).toBe(400);
      const refusalBody = (await refusalResponse.json()) as { readonly code?: string };
      expect(refusalBody.code).toBe("WEB_BUILD_REQUIRED");

      writeFileSync(
        testInfo.outputPath("legacy-bundle-provenance.json"),
        `${JSON.stringify(
          {
            attemptedUrls: handshakes.attempts.map((attempt) => attempt.url),
            commit: LEGACY_PRE_6421_COMMIT,
            entry: legacy.dist.entry,
            entrySha256: loadedEntrySha256,
            handshakes: handshakes.attempts,
            indexSha256: legacy.dist.indexSha256,
            refusalCode: refusalBody.code,
            source: legacy.source,
          },
          null,
          2
        )}\n`
      );
    } finally {
      await handshakes.stop();
    }
  } finally {
    await page.close();
  }
});
