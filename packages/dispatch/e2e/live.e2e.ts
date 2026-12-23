/** @stack real live delivery of writes made after the page loaded */
import { setTimeout as sleep } from "node:timers/promises";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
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
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Locator, test, type WebSocket } from "./test";
import { asUser } from "./users";

const bob = { actor: { kind: "session" as const, id: "bob" }, as: "agent" as const };
let renames = 0;

const DWELL_MS = 1_000;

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

test("live: bob's ask updates alice's Inbox and project badges without reload", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const readingIssue = await createIssue({ project: "CORE", title: "Reading" });
  const targetIssue = await createIssue({ project: "CORE", title: "Needs an answer" });

  const alice = await asUser(browser, "alice");
  const inboxPage = await alice.newPage();
  await inboxPage.goto("/");
  await expect(inboxPage.getByText("Nothing needs you")).toBeVisible();

  const issuePage = await alice.newPage();
  await issuePage.clock.install();
  await issuePage.goto(`/issues/${readingIssue.key}`);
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
    if (url.pathname === "/api/v2/me/inbox" && url.searchParams.get("shape") === "counts") {
      countReads += 1;
    }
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
    await renameUntilShown(viewedHeader, viewedIssue.key, "Viewed issue", () => viewedReads);
    await page.clock.runFor(MIN_REFETCH_INTERVAL_MS);
    // The margin that paragraph names: a read the jump above set going leaves the page at once,
    // and this window in Node is for it to reach Playwright's counter before the counters are
    // cleared, since the page's own clock cannot carry a request across the wire.
    await sleep(100);
    expect(countReads, "Inbox count reads at the page's load").toBeGreaterThan(0);
    countReads = 0;
    pinnedReads = 0;

    await createMessage(otherIssue.key, { body: "Unviewed issue update" }, bob);
    await renameUntilShown(viewedHeader, viewedIssue.key, "Viewed issue", () => viewedReads);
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

test("live: the stream recovers after the connection drops", async ({ browser }, testInfo) => {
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
test("live: a forced server disconnect resumes from the last event id", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Disconnect target" });
  await createMessage(issue.key, { body: "Before disconnect" }, bob);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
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
  const whoami = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/auth/whoami" && response.ok()
  );

  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  const head: string = (await (await whoami).json()).event_head;
  await expect(page.getByText("Before disconnect")).toBeVisible();
  await expect.poll(() => sockets[0]?.resumes).toEqual([head]);
  await createMessage(issue.key, { body: "Seen live before disconnect" }, bob);
  await expect(page.getByText("Seen live before disconnect")).toBeVisible();
  const first = sockets[0];
  if (first === undefined) throw new Error("the page opened no live socket");
  expect(first.events.length).toBeGreaterThan(0);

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

test("live: a change committed while the first live socket fails to open is shown without a reload", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Before the failed handshake" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const loaded: string[] = [];
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
        loaded.push(request.url());
      }
    });
    let opens = 0;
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
    const whoami = page.waitForResponse(
      (response) => new URL(response.url()).pathname === "/auth/whoami" && response.ok()
    );

    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const head: string = (await (await whoami).json()).event_head;
    await expect(page.getByText("Before the failed handshake", { exact: true })).toBeVisible();
    await refused.promise;
    await patchIssue(issue.key, { title: "Committed while the socket was down" }, bob);
    committed.resolve();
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
    expect(resumes[0]).toBe(head);
    expect(opens).toBe(2);
    expect(loaded).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

test("live: a fresh page load opens the socket without reading the event backlog", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Cold-load socket target" });
  for (let index = 0; index < 5; index += 1) {
    await createMessage(issue.key, { body: `Backlog message ${index}` }, bob);
  }

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const eventBacklogReads: string[] = [];
  page.on("request", (request) => {
    const raw = request.url();
    if (!raw.includes("/api/v1/events")) return;
    const url = new URL(raw);
    if (url.pathname === "/api/v1/events") eventBacklogReads.push(url.pathname + url.search);
  });

  const socketOpened = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(page.getByText("Backlog message 4")).toBeVisible();
  await socketOpened;

  expect(eventBacklogReads).toEqual([]);

  await alice.close();
});

test("live: the Reconnecting pill never covers the phone margin sheet toggle @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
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
      listsInFlight += 1;
      mostInFlight = Math.max(mostInFlight, listsInFlight);
    });
    const settle = (request: { url(): string }) => {
      if (listUrl.test(request.url())) listsInFlight -= 1;
    };
    page.on("requestfinished", settle);
    page.on("requestfailed", settle);
    await page.route(listUrl, async (route) => {
      listRequests += 1;
      if (listRequests > 1) {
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
    let newTitle = "";
    for (let attempt = 1; attempt <= 10 && newTitle === ""; attempt += 1) {
      await patchIssue(issue.key, { title: `NEWTITLE ${attempt}` }, bob);
      if (
        await expect(pinnedRow)
          .toContainText(`NEWTITLE ${attempt}`, { timeout: 2_000 })
          .then(() => true)
          .catch(() => false)
      ) {
        newTitle = `NEWTITLE ${attempt}`;
      }
    }
    expect(newTitle).not.toBe("");
    expect(listRequests).toBe(1);
    release();

    await expect(
      page.getByRole("row", { name: `${issue.key} ${newTitle}`, exact: true })
    ).toBeVisible();
    await expect(page.getByRole("row", { name: `${issue.key} OLDTITLE`, exact: true })).toHaveCount(
      0
    );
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
