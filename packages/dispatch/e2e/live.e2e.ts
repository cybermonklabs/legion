/** @stack real live delivery of writes made after the page loaded */
import { setTimeout as sleep } from "node:timers/promises";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type { LandingResponse } from "../web/src/api/types";
import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import {
  createAsk,
  createIssue,
  createMessage,
  createProject,
  disconnectLiveSockets,
  getIssue,
  patchIssue,
  putArchitectureSource,
  putIssueState,
  resolveAsk,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { inboxRow } from "./inbox-pane";
import { isViewerRead, LANDING_PATH, rewriteLanding } from "./landing";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Locator, type Page, test, type WebSocket } from "./test";
import { asUser } from "./users";

// These scenarios exercise the live event feed fanning updates into other open tabs, so
// the counterparty ("bob") is an autonomous session acting through the bearer API —
// only alice's browser needs to be real, since that is what proves the live update.
const bob = { actor: { kind: "session" as const, id: "bob" }, as: "agent" as const };
let renames = 0;

// The reader's dwell on a conversation card before its read mark is written: `DWELL_MS`,
// `web/src/features/shell/useDwell.ts`, which exports nothing a spec can import.
const DWELL_MS = 1_000;

/**
 * bob renames the open issue, again every 2 s, until its header shows the new name from a read
 * of `GET /api/v1/issues/<key>` the page sent after the write (`reads` counts them). Only the
 * page's event feed can bring either, so past this the feed is subscribed and every event
 * written before the rename has been handled.
 */
async function renameUntilShown(
  header: Locator,
  key: string,
  title: string,
  reads: () => number
): Promise<void> {
  for (let attempt = 0; attempt < 10; attempt += 1) {
    renames += 1;
    const renamed = `${title} (rename ${renames})`;
    const loads = reads();
    await patchIssue(key, { title: renamed }, bob);
    const shown = await expect(header)
      .toHaveText(renamed, { timeout: 2_000 })
      .then(() => true)
      .catch(() => false);
    if (shown && reads() > loads) return;
  }
  throw new Error(`no rename of ${key} reached the page in 10 writes 2 s apart`);
}

/**
 * The head of the event log the page signed in at, which its event feed resumes from
 * (`web/src/api/event-feed.ts`), read from the answer that carried it.
 *
 * The read a page makes for its viewer is the landing, whose answer carries the viewer beside
 * the page's own data (`web/src/api/queries.ts`, `readLanding`); `GET /auth/whoami` is what it
 * falls back to where that route is not there to answer, such as a Dispatch older than it. It is
 * one head either way - the landing resolves its caller as whoami does - under the name its own
 * answer gives it.
 *
 * Call it before the navigation: it waits for the first such answer of the page.
 */
async function signInHead(page: Page): Promise<string> {
  const response = await page.waitForResponse(
    (answer) => isViewerRead(new URL(answer.url())) && answer.ok()
  );
  const body = (await response.json()) as Partial<LandingResponse> & {
    readonly event_head?: string;
  };
  const head = body.viewer?.event_head ?? body.event_head;
  if (head === undefined) throw new Error(`${response.url()} answered no event head`);
  return head;
}

// @pr: A two-context race over the live stream: bob's ask has to move alice's Inbox and project badges with no reload.
test("live: bob's ask updates alice's Inbox and project badges without reload @pr", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const readingIssue = await createIssue({ project: "CORE", title: "Reading" });
  const targetIssue = await createIssue({ project: "CORE", title: "Needs an answer" });

  const alice = await asUser(browser, "alice");
  const inboxPage = await alice.newPage();
  await inboxPage.goto("/");
  await expect(inboxPage.getByText("Nothing needs you")).toBeVisible();

  // The badges below are a second read of the count of asks waiting on alice and of the project
  // list, which the scheduler holds back for `MIN_REFETCH_INTERVAL_MS`: this page's clock fires
  // them rather than waiting.
  const issuePage = await alice.newPage();
  await issuePage.clock.install();
  await issuePage.goto(`/issues/${readingIssue.key}`);
  // The sidebar now provides project navigation; an open ask updates its Inbox and
  // project badges without changing the issue route in the other tab.
  const navigation = issuePage.getByRole("navigation", { name: "Navigation" });
  await expect(navigation.locator('a[href="/projects/CORE"]')).toBeVisible();

  const ask = await createAsk(
    targetIssue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship it?" },
    bob
  );
  await issuePage.clock.fastForward(MIN_REFETCH_INTERVAL_MS);

  await expect(navigation.getByRole("link", { name: "Inbox" })).toContainText("1");
  await expect(navigation.locator('a[href="/projects/CORE"]')).toContainText("1");
  expect(issuePage.url()).toContain(readingIssue.key);

  // The question arrives as a row of the list, carrying its first line; from 1280 px the
  // reading column beside it is showing that same row's card (INFRA-575).
  const arrived = inboxRow(inboxPage, ask.id);
  await expect(arrived).toBeVisible();
  await expect(arrived.getByText("Ship it?")).toBeVisible();

  await issuePage.screenshot({
    fullPage: true,
    path: testInfo.outputPath("sidebar-project-badge-live.png"),
  });
  await inboxPage.screenshot({
    fullPage: true,
    path: testInfo.outputPath("inbox-new-ask-live.png"),
  });

  await alice.close();
});

test("live: answering an ask updates the Inbox and project badges immediately", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const readingIssue = await createIssue({ project: "CORE", title: "Reading" });
  const targetIssue = await createIssue({ project: "CORE", title: "Needs an answer" });
  const ask = await createAsk(
    targetIssue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship it?" },
    bob
  );

  const alice = await asUser(browser, "alice");
  const inboxPage = await alice.newPage();
  await inboxPage.goto("/");
  // As the row above: the badges' refetch is held back by `MIN_REFETCH_INTERVAL_MS`.
  const issuePage = await alice.newPage();
  await issuePage.clock.install();
  await issuePage.goto(`/issues/${readingIssue.key}`);
  const navigation = issuePage.getByRole("navigation", { name: "Navigation" });
  await expect(navigation.getByRole("link", { name: "Inbox" })).toContainText("1");
  await expect(navigation.locator('a[href="/projects/CORE"]')).toContainText("1");

  await inboxPage.getByTestId(`ask-${ask.id}`).getByRole("radio", { name: "Yes" }).check();
  await inboxPage
    .getByTestId(`ask-${ask.id}`)
    .getByRole("button", { exact: true, name: "Answer" })
    .click();
  await expect(inboxPage.getByTestId(`ask-${ask.id}`)).toHaveCount(0);
  await issuePage.clock.fastForward(MIN_REFETCH_INTERVAL_MS);

  // The answer happened on a different tab (inboxPage) than the one displaying the
  // sidebar (issuePage), so both badges changing proves the update came from the
  // stream rather than from the mutation's optimistic cache update.
  await expect(navigation.getByRole("link", { name: "Inbox" })).toHaveText("Inbox");
  await expect(navigation.locator('a[href="/projects/CORE"]')).not.toContainText("1");
  expect(issuePage.url()).toContain(readingIssue.key);

  await issuePage.screenshot({
    fullPage: true,
    path: testInfo.outputPath("sidebar-after-answer-live.png"),
  });

  await alice.close();
});

test("live: a message on another issue reads neither the Inbox count nor the pinned list", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const viewedIssue = await createIssue({ project: "CORE", title: "Viewed issue" });
  const otherIssue = await createIssue({ project: "CORE", title: "Unviewed issue" });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  let countReads = 0;
  let pinnedReads = 0;
  let viewedReads = 0;
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const url = new URL(request.url());
    if (url.pathname === "/api/v1/me/asks/waiting-count") countReads += 1;
    if (url.pathname === "/api/v1/issues" && url.searchParams.get("pinned") === "true") {
      pinnedReads += 1;
    }
    if (url.pathname === `/api/v1/issues/${viewedIssue.key}`) viewedReads += 1;
  });

  try {
    await page.clock.install();
    await page.goto(`/issues/${viewedIssue.key}`);
    await expect(
      page.getByRole("navigation", { name: "Navigation" }).locator('a[href="/projects/CORE"]')
    ).toBeVisible();
    const viewedHeader = page.getByTestId("issue-header").getByRole("heading", { level: 1 });
    // The first rename proves the feed is subscribed, so the message below reaches this page.
    await renameUntilShown(viewedHeader, viewedIssue.key, "Viewed issue", () => viewedReads);
    // Anything the first rename scheduled fires on this clock, and is then cleared with the
    // counters below; the margin is for the request reaching Playwright's counter.
    await page.clock.runFor(MIN_REFETCH_INTERVAL_MS);
    // The margin that paragraph names: a read the jump above set going leaves the page at once,
    // and this window in Node is for it to reach Playwright's counter before the counters are
    // cleared, since the page's own clock cannot carry a request across the wire.
    await sleep(100);
    expect(countReads, "waiting-count reads at the page's load").toBeGreaterThan(0);
    countReads = 0;
    pinnedReads = 0;

    await createMessage(otherIssue.key, { body: "Unviewed issue update" }, bob);
    // Events reach the page in order, so once a rename written after the message shows, the
    // message's event has been handled too. A rename moves neither read: the issue has no pinned
    // row, and a title moves no count of asks.
    await renameUntilShown(viewedHeader, viewedIssue.key, "Viewed issue", () => viewedReads);
    // The page's own timers: the 100 ms event batch and a refresh the scheduler holds back for
    // `MIN_REFETCH_INTERVAL_MS` both fall due inside this jump, so a read either owed is sent and
    // counted; the margin is for the request reaching Playwright's counter.
    await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + 100);
    // The margin that paragraph names: a read either timer owed leaves the page in the jump
    // above, and this window in Node is for it to reach Playwright's counter, which the page's
    // own clock cannot move it to. A read that never happens marks nothing else to wait on.
    await sleep(100);

    expect([countReads, pinnedReads]).toEqual([0, 0]);
  } finally {
    await alice.close();
  }
});

test("live: an agent message makes a read issue appear in the project's Unread filter", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Unread after agent message" });
  await putIssueState(issue.key, { last_read_seq: (await getIssue(issue.key)).last_seq });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.goto("/projects/CORE?unread=1");
    await expect(page.getByRole("heading", { name: "Core" })).toBeVisible();
    await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
    await expect(page.getByText("Unread after agent message")).toHaveCount(0);

    await createMessage(issue.key, { body: "This should make the issue unread" }, bob);

    await expect(page.getByText("Unread after agent message")).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("live: closing a grandchild updates every loaded ancestor's Children rollup", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const root = await createIssue({ project: "CORE", title: "Root" });
  const child = await createIssue({ parent: root.key, project: "CORE", title: "Child" });
  const grandchild = await createIssue({ parent: child.key, project: "CORE", title: "Grandchild" });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.goto(`/issues/${root.key}/children`);
    const childRow = page
      .getByRole("tabpanel")
      .locator("li")
      .filter({ hasText: `${child.key} · Child` });
    await expect(childRow).toContainText("0/2 done");

    await patchIssue(grandchild.key, { status: "done" });

    await expect(childRow).toContainText("1/2 done");
  } finally {
    await alice.close();
  }
});

test("live: resolving an ask updates its pinned issue's open-ask count", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pinned ask" });
  const ask = await createAsk(issue.key, { question: "Still open?" }, bob);
  await putIssueState(issue.key, { pinned: true });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  let pinnedReads = 0;
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (
      request.method() === "GET" &&
      url.pathname === "/api/v1/issues" &&
      url.search === "?pinned=true"
    ) {
      pinnedReads += 1;
    }
  });
  try {
    // The pinned refetch the resolve below asks for is held back by `MIN_REFETCH_INTERVAL_MS`.
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Pinned" })).toBeVisible();
    const pinned = page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: new RegExp(`${issue.key}.*Pinned ask`) });
    await expect(pinned).toContainText("1");
    pinnedReads = 0;

    await resolveAsk(ask.id, { kind: "retracted", reason: "No longer needed" }, bob);
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);

    await expect.poll(() => pinnedReads).toBe(1);
    await expect(pinned).toHaveText(`${issue.key}Pinned ask`);
  } finally {
    await alice.close();
  }
});

test("live: another request's source update refreshes Settings without reload", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({ "legion/arch": { contents: "read", installation_id: 101 } });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.goto("/settings");
    await expect(page.getByText("No architecture sources yet.")).toBeVisible();

    await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });

    await expect(page.getByRole("cell", { exact: true, name: "legion/arch" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("live: new events on the open issue appear in Conversation and mark it read as they are viewed", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Conversation target" });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
    "aria-selected",
    "true"
  );

  await createMessage(issue.key, { body: "Live message from bob" }, bob);

  await expect(page.getByText("Live message from bob")).toBeVisible();
  // The mark is written once the reader has dwelt on the newest card (`DWELL_MS`), a page timer
  // the page's own clock spends; the jump repeats because the timer is armed only once the
  // observer has reported the card.
  await expect
    .poll(
      async () => {
        await page.clock.runFor(DWELL_MS);
        return page.evaluate(async (key) => {
          const response = await fetch("/api/v1/me/state");
          const state = (await response.json()) as Record<string, { last_read_seq: number }>;
          return state[key]?.last_read_seq ?? 0;
        }, issue.key);
      },
      { intervals: [50, 50, 100, 100, 250] }
    )
    .toBeGreaterThan(0);

  await alice.close();
});

// @pr: The live socket: the stream has to recover after the connection drops.
test("live: the stream recovers after the connection drops @pr", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reconnect target" });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const socketOpened = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.goto("/");
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  const socket = await socketOpened;
  await expect(page.getByText("Reconnecting")).toHaveCount(0);

  // D10: the pill must never move the reading surface. It has to render as an
  // overlay (not push content in flow), so the main heading's box stays put both
  // while it appears and after it goes away.
  const heading = page.locator("main").getByRole("heading", { name: "Inbox" });
  const boundsBeforeOutage = await heading.boundingBox();

  const closed = socket.waitForEvent("close");
  await alice.setOffline(true);
  await closed;
  await expect(page.getByText("Reconnecting")).toBeVisible();
  expect(await heading.boundingBox()).toEqual(boundsBeforeOutage);
  await page.screenshot({ fullPage: true, path: testInfo.outputPath("reconnecting-pill.png") });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Missed while offline?" },
    bob
  );
  // Nothing can arrive: the context is offline. The window is the margin a stray delivery would
  // need, not an outage long enough to be worth waiting out - what the row proves is that the ask
  // written during the outage arrives on the reconnect below.
  await sleep(250);
  await expect(page.getByText("Missed while offline?")).toHaveCount(0);

  await alice.setOffline(false);

  await expect(page.getByText("Reconnecting")).toHaveCount(0);
  const arrived = inboxRow(page, ask.id);
  await expect(arrived).toBeVisible();
  await expect(arrived.getByText("Missed while offline?")).toBeVisible();
  expect(await heading.boundingBox()).toEqual(boundsBeforeOutage);

  await alice.close();
});

// SLOW(>=2s): two live sockets, each with its own subscribe and replay, and the two messages
// written across the forced disconnect between them.
// @pr: The live socket: after a forced server disconnect the page resumes from the last event id, so nothing written across it is lost.
test("live: a forced server disconnect resumes from the last event id @pr", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Disconnect target" });
  await createMessage(issue.key, { body: "Before disconnect" }, bob);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  // Each live socket the page opens, in order: the id of every event frame it received, the
  // resume of every event feed subscribe it sent, and each events_start's `replay_complete`.
  const sockets: {
    readonly events: string[];
    readonly resumes: (string | undefined)[];
    readonly socket: WebSocket;
    readonly starts: (boolean | undefined)[];
  }[] = [];
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    const seen = {
      events: [] as string[],
      resumes: [] as (string | undefined)[],
      socket,
      starts: [] as (boolean | undefined)[],
    };
    sockets.push(seen);
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as {
        readonly type?: string;
        readonly id?: string;
        readonly replay_complete?: boolean;
      };
      if (frame.type === "event" && frame.id !== undefined) seen.events.push(frame.id);
      if (frame.type === "events_start") seen.starts.push(frame.replay_complete);
    });
    socket.on("framesent", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as {
        readonly type?: string;
        readonly view?: { readonly kind?: string };
        readonly resume?: { readonly since?: string };
      };
      if (frame.type === "subscribe" && frame.view?.kind === "events") {
        seen.resumes.push(frame.resume?.since);
      }
    });
  });
  const signedIn = signInHead(page);

  // The reconnect draw the disconnect below arms is spent on the page's clock.
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  const head = await signedIn;
  await expect(page.getByText("Before disconnect")).toBeVisible();
  // The first subscription resumes from the sign-in check's head.
  await expect.poll(() => sockets[0]?.resumes).toEqual([head]);
  await createMessage(issue.key, { body: "Seen live before disconnect" }, bob);
  await expect(page.getByText("Seen live before disconnect")).toBeVisible();
  const first = sockets[0];
  if (first === undefined) throw new Error("the page opened no live socket");
  expect(first.events.length).toBeGreaterThan(0);

  // A 1012 restart opens the socket after a draw from [0, RECONNECT_SPREAD_MS) and resumes the
  // event feed after the last event the closed socket carried, which Dispatch's log still holds:
  // its start says the replay covers the gap, so the page refreshes nothing for it. The draw is
  // spent on the page's clock, which can only happen once the close has reached the page.
  const closed = first.socket.waitForEvent("close");
  await disconnectLiveSockets();
  await closed;
  await page.clock.fastForward(RECONNECT_SPREAD_MS);
  await expect.poll(() => sockets[1]?.resumes.length ?? 0).toBe(1);
  expect(sockets).toHaveLength(2);
  const last = first.events.at(-1);
  expect(sockets[1]?.resumes).toEqual([last]);
  expect(BigInt(last ?? "0")).toBeGreaterThan(BigInt(head));
  await expect.poll(() => sockets[1]?.starts).toEqual([true]);

  await createMessage(issue.key, { body: "Missed during disconnect" }, bob);
  await expect(page.getByText("Missed during disconnect")).toBeVisible();

  await alice.close();
});

// The page's first live socket fails its opening handshake. A change committed before the next one
// opens still reaches the page, with no reload: the page tries again, and its event feed resumes
// from the sign-in check's head, so Dispatch replays the change on it.
test("live: a change committed while the first live socket fails to open is shown without a reload", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Before the failed handshake" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // Every document the page fetched for itself: its first load, and a reload if there were one.
    // The `load` event is not that count - Playwright's Firefox fires one for the initial
    // `about:blank` - while a reload is a navigation request of the main frame in every engine.
    const loaded: string[] = [];
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
        loaded.push(request.url());
      }
    });
    let opens = 0;
    // The event feed's subscribes the second socket carried to Dispatch, in order.
    const resumes: (string | undefined)[] = [];
    const refused = Promise.withResolvers<void>();
    const committed = Promise.withResolvers<void>();
    await page.routeWebSocket(isLiveSocketUrl, async (route) => {
      opens += 1;
      if (opens === 1) {
        await route.close({ code: 1006, reason: "the opening handshake failed" });
        refused.resolve();
        return;
      }
      await committed.promise;
      const server = route.connectToServer();
      route.onMessage((message) => {
        const frame = JSON.parse(String(message)) as {
          readonly type?: string;
          readonly view?: { readonly kind?: string };
          readonly resume?: { readonly since?: string };
        };
        if (frame.type === "subscribe" && frame.view?.kind === "events") {
          resumes.push(frame.resume?.since);
        }
        server.send(message);
      });
    });
    const signedIn = signInHead(page);

    // The second socket waits a draw from [0, RECONNECT_SPREAD_MS) armed when the first
    // handshake failed (`web/src/api/live-socket.ts`), which the page's own clock spends.
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const head = await signedIn;
    await expect(page.getByText("Before the failed handshake", { exact: true })).toBeVisible();
    await refused.promise;
    await patchIssue(issue.key, { title: "Committed while the socket was down" }, bob);
    committed.resolve();
    // The jump repeats because the draw is armed only once the refusal has reached the page.
    await expect
      .poll(
        async () => {
          await page.clock.runFor(RECONNECT_SPREAD_MS);
          return opens;
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toBe(2);

    await expect(
      page.getByText("Committed while the socket was down", { exact: true })
    ).toBeVisible();
    // The first subscribe the page ever sent rode the second socket, and resumed from the sign-in
    // check's head: the patch is above it, so Dispatch replayed it there.
    expect(resumes[0]).toBe(head);
    expect(opens).toBe(2);
    expect(loaded).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

test("live: a fresh page load opens the socket at the current head and stays within a bounded request budget", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Budget target" });
  for (let index = 0; index < 5; index += 1) {
    await createMessage(issue.key, { body: `Backlog message ${index}` }, bob);
  }

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  // The page's clock, installed before the first byte of the load and paused on the spot, so the
  // only time this page ever sees is the time this row spends below. One fresh load is the whole
  // of what this row measures, and the shell arms pollers that refetch on cadences of their own
  // - the agent registry every `AGENT_REGISTRY_POLL_MS`, the Inbox's credential list on the same
  // 15 s. On the wall clock those ticks land while a slow machine is still settling the load,
  // and a request the load never made joins the set. A poll fifteen seconds after a load is the
  // poller doing its job and no part of what the load asked for. On a paused clock no cadence is
  // ever reached, because the page's own time stops at `pageTimeWindow` below, a third of the
  // shortest of them - so the set holds the requests of the load however slowly the machine runs.
  //
  // Paused, the page runs nothing that waits on a timer, so every wait of this row spends its
  // clock rather than the machine's: a step at a time, since a timer armed between two steps
  // needs a step after it, and a single jump the length of the window would leave none. The
  // step is a quarter of the shortest wait the load makes (the dwell below), and the window is
  // 2.5 times the 2,000 ms of page time the whole load was measured to need, of which 1,000 ms
  // is the paint.
  //
  // `pauseAt` is the only call that stops the clock, and it is the only one that can refuse:
  // it fast-forwards to the moment it is given and throws "Cannot fast-forward to the past" for
  // a moment already gone (`ClockController._innerFastForwardTo`, playwright-core's
  // coreBundle.js). The clock runs from the install - the injected clock resumes itself
  // (`inject()`, same file) - so pausing AT the installed moment is a race the machine wins
  // whenever it spends a millisecond between the two calls, and it loses a loaded run on the
  // setup rather than on the set. The pause is therefore a minute ahead of the install, which
  // the gap between these two lines cannot reach: the row is killed at 60 s (`testTimeout`,
  // e2e/playwright.config.ts), so a gap that long never gets here to be measured. Moving the
  // clock forward fires any armed timer once; none is armed here, because this runs on the
  // blank page before the navigation, and the pollers are armed after it and count their
  // cadence from the paused clock.
  const pageClockStart = Date.now();
  const pauseAhead = 60_000;
  await page.clock.install({ time: pageClockStart });
  await page.clock.pauseAt(pageClockStart + pauseAhead);
  const clockStep = DWELL_MS / 4;
  const pageTimeWindow = AGENT_REGISTRY_POLL_MS / 3;
  let pageTimeSpent = 0;
  const spendPageTime = async (): Promise<void> => {
    if (pageTimeSpent >= pageTimeWindow) return;
    pageTimeSpent += clockStep;
    await page.clock.runFor(clockStep);
  };
  const apiRequestPaths: string[] = [];
  page.on("request", (request) => {
    // Called for every request of a cold load this row measures, so the cheap string test comes
    // first: a path under /api/v1/ or /auth/ always shows in the raw URL.
    const raw = request.url();
    if (!(raw.includes("/api/v1/") || raw.includes("/auth/"))) return;
    const url = new URL(raw);
    if (url.pathname.startsWith("/api/v1/") || url.pathname.startsWith("/auth/")) {
      apiRequestPaths.push(url.pathname + url.search);
    }
  });

  const socketOpened = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.goto(`/issues/${issue.key}/conversation`);
  // The page paints the backlog once React's own work has run, which waits a page timer like
  // everything else here, so the wait for it spends the clock too.
  await expect
    .poll(
      async () => {
        await spendPageTime();
        return page.getByText("Backlog message 4").isVisible();
      },
      {
        intervals: [50, 50, 100, 100, 250],
        message: "the backlog paints once the load's own page timers are spent",
      }
    )
    .toBe(true);
  await socketOpened;

  // The socket is outside the HTTP request budget, and the sign-in check carries its event head.
  expect(apiRequestPaths.filter((path) => path.split("?")[0] === "/api/v1/events")).toEqual([]);

  // Painting the message can precede the last opening request: the read mark and what that write
  // refreshes wait on the reader's dwell, a page timer the row spends below. Wait for the exact
  // set rather than reading a count at that instant, so both missing and eager hidden-panel reads
  // fail.
  const firstLoad = [
    // The one read the page makes for its viewer, which carries the shell every page draws and
    // the issue this address names, at the tab it names (`web/src/api/queries.ts`, `readLanding`,
    // `landingReadOf`). The sidebar's Pinned and Projects, the viewer's state, the issue's detail,
    // its comments, its message threads, the margin's own ask list, its subscribers, the
    // project's architecture sources, the Agents badge's state and the Inbox badge's reply count
    // each ride this one answer and are seeded under the key that read's own reader holds
    // (`seedShell`, `seedIssuePage`), so the page asks none of their routes at all and none is
    // below. The header's repository control shares the Projects list for the project's default
    // repository, so it asks no route of its own either.
    `${LANDING_PATH}?page=issue&key=${issue.key}&tab=conversation`,
    // The states of the sessions the page draws - bob, who wrote the backlog - which the page
    // reads in place of the full agents list (`features/refs/agent-registry.ts`). The landing
    // seeds no states read, so this one goes out beside it.
    `/api/v1/agents/states?id=${bob.actor.id}`,
    // The one-row event reads the unread mark needs. The issue's head is read once. The first
    // event past the reader's watermark is read at each watermark this load has: `after=0`,
    // since alice has never read this issue, and then `after=6` - the issue's six events, which
    // are what the read mark this load writes covers - because that mark moves the watermark,
    // and the watermark is in the read's own key.
    `/api/v1/issues/${issue.key}/events?after=0&limit=1`,
    `/api/v1/issues/${issue.key}/events?after=6&limit=1`,
    `/api/v1/issues/${issue.key}/events?limit=1&order=desc`,
    // The read mark the page writes for the issue the reader opened - the one request of this
    // load that is not a read, and here because the set is every request the load makes - and
    // the viewer's state read again once that write lands.
    `/api/v1/me/issues/${issue.key}/state`,
    "/api/v1/me/state",
    // The count of asks waiting on the viewer, one of the three reads the Inbox entry's number
    // adds up (`features/inbox/useInboxCount.ts`). The landing carries the other two - the
    // credential requests and the reply count - but not this one, so the sidebar reads it on its
    // own route.
    "/api/v1/me/asks/waiting-count",
    // The Conversation's own ask list, which carries each ask's thread
    // (`/api/v1/issues/<KEY>/asks?state=all&thread=1`), and its list of the issue's phase
    // handoffs (`/api/v1/issues/<KEY>/handoffs`) are NOT in this set. The landing names the
    // Conversation, so its answer carries both and seeds each under the key the tab reads it by
    // (`seedIssuePage`, `issueAskThreadsQuery`, `handoffsQuery`), where the client's 30,000 ms
    // `staleTime` leaves them fresh, so the tab asks neither route on this load.
    // The block schema is NOT in this set, and not because the landing carries it: the page's
    // own build carries it (`web/src/features/doc/schema.ts`, `compiledBlockSchema`), so no
    // document surface asks `/api/v1/schema/blocks` for it at all.
    // The navigation rail's Priorities entry is NOT in this set. Its badge is the two fault
    // counts added (`?summary=true` answers those two numbers and neither fault list), and the
    // landing carries those two counts and seeds them under the key the rail reads them by
    // (`seedShell`, `prioritySummaryQuery`), where the client's 30,000 ms `staleTime` leaves them
    // fresh, so the rail sends no read of its own on this load.
    // The credential requests the Inbox counts are NOT in this set either. The landing carries
    // that list - this harness runs a broker, which answers it - and seeds it under this route's
    // own key (`seedShell`), where the client's 30,000 ms `staleTime` (`web/src/main.tsx`) leaves
    // it fresh, so no reader of it fetches on mount. The list's own poll reads it again every 15
    // seconds, the cadence the agent registry polls on as well, and the page's paused clock
    // (above) never reaches that tick: it is the poller's, not the load's. A Dispatch whose
    // landing answers null for the list leaves that key unseeded, and its own fresh load does
    // read this route, since nothing but the route tells "could not read it" from "nothing to
    // read"; that is a deployment with no secrets broker, which this harness is not.
  ].sort();
  // The tail of the load waits on a timer of the page as well: the read mark rides the reader's
  // dwell on the newest card (`DWELL_MS`), and the event read and the viewer-state read that
  // write triggers follow it.
  await expect
    .poll(
      async () => {
        await spendPageTime();
        return [...apiRequestPaths].sort();
      },
      { intervals: [50, 50, 100, 100, 250] }
    )
    .toEqual(firstLoad);

  // The rest of the window, spent with the set already whole: three more seconds of the page's
  // own time in which the load may ask for nothing. This is the half of the claim the wait above
  // cannot make on its own - that wait ends the moment the set matches, so a request landing a
  // moment later would go unseen - and the window is the page's own time rather than the
  // machine's, so no poll of the shell's can fall inside it however long the machine takes to
  // spend it.
  while (pageTimeSpent < pageTimeWindow) await spendPageTime();
  expect([...apiRequestPaths].sort()).toEqual(firstLoad);

  await alice.close();
});

test("live: the Reconnecting pill never covers the phone margin sheet toggle @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  // #844 hides the margin sheet's `<aside>` (and its toggle) entirely when no
  // issue is open, so the toggle only exists on an issue page.
  const issue = await createIssue({ project: "CORE", title: "Margin toggle target" });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.goto(`/issues/${issue.key}`);

  const toggle = page.getByRole("button", { name: /Open review panel/ });
  await expect(toggle).toBeVisible();

  await alice.setOffline(true);
  const pill = page.getByTestId("connection-pill");
  await expect(pill).toBeVisible();

  // The waits above drew the toggle and the pill, and a drawn element has a box, so it is there.
  const toggleBox = await toggle.boundingBox();
  // The pill was waited for above as well, so its box is there as the toggle's is.
  const pillBox = await pill.boundingBox();
  expect(toggleBox).not.toBeNull();
  expect(pillBox).not.toBeNull();
  if (toggleBox !== null && pillBox !== null) {
    const intersects =
      toggleBox.x < pillBox.x + pillBox.width &&
      toggleBox.x + toggleBox.width > pillBox.x &&
      toggleBox.y < pillBox.y + pillBox.height &&
      toggleBox.y + toggleBox.height > pillBox.y;
    expect(intersects).toBe(false);
  }

  await page.screenshot({
    fullPage: true,
    path: testInfo.outputPath("pill-clears-sheet-toggle.png"),
  });

  await alice.setOffline(false);
  await alice.close();
});

test("live: an event during a project list's first load fetches it again once that load lands, never beside it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "OLDTITLE" });
  // Pinned, so the sidebar's pinned row shows the rename: the one sign on this page that the
  // event was handled while the list's first load is still held.
  await putIssueState(issue.key, { pinned: true });

  const alice = await asUser(browser, "alice");
  const { promise: released, resolve: release } = Promise.withResolvers<void>();
  try {
    const page = await alice.newPage();
    const { promise: inFlight, resolve: reachedServer } = Promise.withResolvers<void>();
    const listUrl = /\/api\/v1\/issues\?project=CORE/;
    let listRequests = 0;
    let listsInFlight = 0;
    let mostInFlight = 0;
    page.on("request", (request) => {
      if (!listUrl.test(request.url())) return;
      listRequests += 1;
      listsInFlight += 1;
      mostInFlight = Math.max(mostInFlight, listsInFlight);
    });
    const settle = (request: { url(): string }) => {
      if (listUrl.test(request.url())) listsInFlight -= 1;
    };
    page.on("requestfinished", settle);
    page.on("requestfailed", settle);
    // The landing carries the board's open issues and seeds them under the key the board reads
    // them by (`web/src/api/queries.ts`, `seedBoardPage`), so a page given them asks the board's
    // own route only for a read after that. Here the landing answers that part null, as a
    // Dispatch that could not read it answers, which the seed leaves to the board's own route,
    // so the list's first load is the board's own read (`rewriteLanding`, `e2e/landing.ts`). It
    // cannot be the landing: while the landing is out the page mounts nothing and opens no
    // socket, so no event could reach it and no list read could go out beside it.
    await rewriteLanding(page, (answer) => ({
      ...answer,
      page: {
        ...answer.page,
        board: answer.page.board === null ? null : { ...answer.page.board, issues: null },
      },
    }));
    // The list's first request is answered by the server now and held on the wire, so the body
    // that eventually lands is genuinely older than the event below; any later one goes straight
    // through.
    let routed = 0;
    await page.route(listUrl, async (route) => {
      routed += 1;
      if (routed > 1) {
        await route.continue();
        return;
      }
      const body = await (await route.fetch()).text();
      reachedServer();
      await released;
      await route.fulfill({ body, contentType: "application/json", status: 200 });
    });

    await page.clock.install();
    await page.goto("/projects/CORE");
    const pinnedRow = page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: issue.key });
    await expect(pinnedRow).toContainText("OLDTITLE");
    await inFlight;
    // Renamed while that read is held, so the body it carries is older than this write. The
    // page's event feed resumes from the head its landing carried, which the landing read before
    // this write, so the rename reaches the page whether its socket opened before the write or
    // after it: one write is enough.
    const newTitle = "NEWTITLE";
    await patchIssue(issue.key, { title: newTitle }, bob);
    // The pinned row shows the rename while the list's first load is still held: the feed is
    // open and the event was handled while that load was in flight, within 2 s.
    await expect(pinnedRow).toContainText(newTitle, { timeout: 2_000 });
    // The event did not start a second request beside the held one.
    expect(listRequests).toBe(1);
    release();

    // The held body predates the rename; the list is fetched again once it lands.
    await expect(
      page.getByRole("row", { name: `${issue.key} ${newTitle}`, exact: true })
    ).toBeVisible();
    await expect(page.getByRole("row", { name: `${issue.key} OLDTITLE`, exact: true })).toHaveCount(
      0
    );
    // The 100 ms event batch and the refresh the scheduler holds back for
    // `MIN_REFETCH_INTERVAL_MS` fire inside this jump, so a third request would already be
    // counted; the margin is for the request reaching Playwright's counter.
    await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + 100);
    // The margin that paragraph names: a third request would leave the page inside the jump
    // above, and this window in Node is for it to reach Playwright's counter; a request that is
    // never made marks nothing else the row could wait on.
    await sleep(100);
    expect([listRequests, mostInFlight]).toEqual([2, 1]);
  } finally {
    release();
    await alice.close();
  }
});
