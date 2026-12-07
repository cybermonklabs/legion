/** @stack real browser lists follow listener, broker and Dispatch writes over the live socket;
 *  the browser clock exposes obsolete polling timers without waiting five wall-clock minutes */
import type { LiveClientFrame, LiveServerFrame } from "@legion/contracts";

import { agentIn, writer } from "./agent-name";
import { agentRow, boxSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createBroadcast,
  createIssue,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { inboxRow } from "./inbox-pane";
import { sidebarInbox } from "./inbox-threads";
import {
  atLeastOne,
  byDeadline,
  isListKind,
  LIST_KINDS,
  LIST_ROUTES,
  listFrames,
  quietFor,
  reportedListViews,
} from "./list-views";
import { isLiveSocketUrl, watchFrameTexts } from "./live-socket-watch";
import { tmuxPlace } from "./machines";
import { pauseClock } from "./page-clock";
import { commentField, openRefPicker } from "./ref-picker";
import { setHidden } from "./shell";
import { type BrowserContext, expect, type Page, test, type WebSocketRoute } from "./test";
import { asUser } from "./users";
import { recordWireReads, type WireReads } from "./wire-reads";

const LOAD_MS = 30_000;
const AGENTS_MS = 10_000;
const INBOX_MS = 5_000;
const BROKER_MS = 20_000;
const COUNT_ROUTES =
  /^\/api\/v1\/(?:me\/asks\/(?:waiting-count|by-session)|projects\/[^/]+\/asks\/waiting-count)$/;
const WINDOW_READS = [
  "/api/v1/agents",
  "/api/v2/agents",
  "/api/v1/agents/states",
  "/api/v2/agents/states",
  "/api/v1/credential-requests",
  "/api/v2/credential-requests",
  "/api/v1/inbox",
  "/api/v1/me/asks/waiting-count",
  "/api/v1/me/asks/by-session",
  "/api/v1/projects/CORE/asks/waiting-count",
];
const HOST = "list-view-box";
const initial = boxSession("00000000-7334-4000-8000-000000000011", "Original worker", {
  host: HOST,
  machine_id: HOST,
  tmux_place: tmuxPlace(),
});
const joined = boxSession("00000000-7334-4000-8000-000000000012", "Joined worker", {
  host: HOST,
  machine_id: HOST,
  tmux_place: tmuxPlace({ pane_id: "%1", pane_index: 1 }),
});

async function seedPage() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Live list readers" });
  await patchIssue(issue.key, { status: "todo" });
  await createAsk(
    issue.key,
    { question: "Already open in the margin?" },
    writer(initial.session_id, initial.title)
  );
  await setLiveSessions([initial]);
  return issue;
}

/** Attaches before navigation, including to every page of a context in the multi-page row. */
function requestsOf(page: Page): URL[] {
  const sent: URL[] = [];
  page.on("request", (request) => {
    if (request.method() === "GET") sent.push(new URL(request.url()));
  });
  return sent;
}

async function loaded(page: Page): Promise<void> {
  await byDeadline(
    "UNKNOWN: the shell's credential view must answer",
    Date.now(),
    LOAD_MS,
    () => reportedListViews(page),
    (views) => (views.credential_requests?.seq ?? 0) > 0
  );
}

/** The live sockets a row routed to Dispatch: each one in the order the page opened it, and those
 *  that neither the page nor Dispatch has closed, the only ones a synthetic heartbeat reaches. */
interface RoutedSockets {
  readonly all: WebSocketRoute[];
  readonly open: Set<WebSocketRoute>;
}

/** Routes `route` to Dispatch both ways, handing each side's close code to the other, and keeps it
 *  in `routed.open` until either side closes it. `closed`, where given, is told which side closed
 *  it first, and with what code. Answers the connection to Dispatch. */
function routeToDispatch(
  route: WebSocketRoute,
  routed: RoutedSockets,
  closed?: (by: "page" | "dispatch", code: number | undefined) => void
): WebSocketRoute {
  routed.all.push(route);
  routed.open.add(route);
  const server = route.connectToServer();
  route.onClose((code, reason) => {
    if (!routed.open.delete(route)) return;
    closed?.("page", code);
    void server.close({ code, reason });
  });
  server.onClose((code, reason) => {
    if (!routed.open.delete(route)) return;
    closed?.("dispatch", code);
    void route.close({ code, reason });
  });
  return server;
}

/** Run every due callback, settling its HTTP work before the next clock step. A single
 *  fastForward coalesces intervals, and an unsettled fetch can hide a later interval through
 *  query deduplication. Each step's final millisecond drains TanStack's batched notifications.
 *  The server's real heartbeat does not advance with the page clock: add transport-only
 *  heartbeats at its 15 s cadence, forwarding all actual server traffic unchanged. A heartbeat
 *  goes only to a socket neither side has closed, so a socket the page let go, for silence or a
 *  refusal, gets none, and its replacement is a socket of its own that the row counts. Answers,
 *  for each 15 s mark of the window, how many open sockets that mark's heartbeat reached. */
async function runTimerWindow(
  page: Page,
  reads: WireReads,
  sockets: RoutedSockets,
  windowMs: number
): Promise<number[]> {
  atLeastOne(sockets.all.length, "live sockets before the timer window");
  const reached: number[] = [];
  for (let elapsed = 0; elapsed < windowMs; elapsed += 1_000) {
    if (elapsed % 15_000 === 0) {
      reached.push(sockets.open.size);
      for (const socket of sockets.open) socket.send(JSON.stringify({ type: "heartbeat" }));
      await reads.settle(WINDOW_READS);
    }
    await page.clock.runFor(999);
    await reads.settle(WINDOW_READS);
    await page.clock.runFor(1);
    await reads.settle(WINDOW_READS);
  }
  return reached;
}

for (const route of [
  "issue",
  "agents",
  "machine",
  "inbox",
  "project",
  "broadcast",
  "settings",
] as const) {
  // SLOW(>=2s): the page's initial views and count reads, then five quiet minutes on page.clock.
  test(`web: quiet ${route} sends no list read or timed count read in five minutes, load included`, async ({
    browser,
  }) => {
    test.setTimeout(45_000);
    const issue = await seedPage();
    const broadcast =
      route === "broadcast"
        ? await createBroadcast({
            body: "A quiet broadcast",
            delivery: "aside",
            session_ids: [initial.session_id],
          })
        : undefined;
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.clock.install();
      const requests = requestsOf(page);
      const views = listFrames(page);
      const reads = await recordWireReads(page);
      const sockets: RoutedSockets = { all: [], open: new Set() };
      await page.routeWebSocket(isLiveSocketUrl, (route) => {
        routeToDispatch(route, sockets);
      });
      const path = {
        agents: "/agents",
        broadcast: `/agents/broadcasts/${broadcast?.id}`,
        inbox: "/",
        issue: `/issues/${issue.key}/conversation`,
        machine: `/machines/${HOST}`,
        project: "/projects/CORE/issues",
        settings: "/settings",
      }[route];
      await page.goto(path);
      // A shell around a failed or wrong route is not the page whose quiet cost is measured.
      const heading = {
        agents: "Agents",
        broadcast: "Broadcast to 1 agent",
        inbox: "Inbox",
        issue: issue.title,
        machine: HOST,
        project: "Core",
        settings: "Settings",
      }[route];
      await expect(
        page.getByRole("heading", { level: 1, name: heading, exact: true })
      ).toBeVisible();
      // These readiness conditions read only what the page draws, so a build that still polls
      // reaches the request budget and fails on its HTTP reads rather than on a missing report.
      await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*1$/);
      if (route === "agents") await expect(agentRow(page, initial.session_id)).toBeVisible();
      if (route === "machine")
        await expect(page.getByText("1 session · 1 in a pane", { exact: true })).toBeVisible();
      if (route === "inbox")
        await expect(
          page.locator("[data-inbox-row]").filter({ hasText: "Already open in the margin?" })
        ).toBeVisible();
      if (route === "issue")
        await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
      if (route === "project")
        await expect(page.locator(`[data-issue-row="${issue.key}"]`)).toBeVisible();
      if (route === "broadcast")
        await expect(page.getByRole("article", { name: initial.title, exact: true })).toBeVisible();
      const mounted = ["/api/v1/me/asks/waiting-count"];
      if (route === "agents" || route === "machine") mounted.push("/api/v1/me/asks/by-session");
      if (route === "project") mounted.push("/api/v1/projects/CORE/asks/waiting-count");
      await pauseClock(page);
      await reads.settle(WINDOW_READS);
      const atLoad = requests
        .filter((url) => COUNT_ROUTES.test(url.pathname))
        .map((url) => url.pathname)
        .sort();
      // Capture load separately, but assert the count routes only after the list budget, so a
      // build that reads the Inbox here fails on its list reads, not on readiness.
      const listAtLoad = requests.filter((url) => LIST_ROUTES.test(url.pathname)).length;
      const reached = await runTimerWindow(page, reads, sockets, 5 * 60_000);
      expect(views.sockets.opened, "the healthy transport must not reconnect").toHaveLength(1);
      expect(views.sockets.open.size, "the original live socket stays open").toBe(1);
      expect(reached, "each of the window's 20 heartbeats reaches the one open socket").toEqual(
        Array.from({ length: 20 }, () => 1)
      );
      const listReads = requests.filter((url) => LIST_ROUTES.test(url.pathname));
      console.log(
        `c-web-polls quiet ${route}: 300000ms, 20 opportunities at 15s; list reads at load=${listAtLoad}; after window=${JSON.stringify(
          Object.fromEntries(
            [...new Set(listReads.map((url) => url.pathname))].map((path) => [
              path,
              listReads.filter((url) => url.pathname === path).length,
            ])
          )
        )}`
      );
      expect(listReads.map(String)).toEqual([]);
      expect(atLoad).toEqual([...mounted].sort());
      expect(
        requests
          .filter((url) => COUNT_ROUTES.test(url.pathname))
          .map((url) => url.pathname)
          .sort()
      ).toEqual(atLoad);
      atLeastOne(requests.length, `${route}'s initial requests`);
      if (route !== "inbox") {
        expect(
          views.sockets.sent.filter(
            (frame) => frame.type === "subscribe" && frame.view.kind === "inbox"
          ),
          "the mounted sidebar holds no Inbox view"
        ).toEqual([]);
      }
    } finally {
      await context.close();
    }
  });
}

interface OpenPage {
  page: Page;
  requests: URL[];
}

async function openPage(context: BrowserContext, path: string): Promise<OpenPage> {
  const page = await context.newPage();
  await page.clock.install();
  const requests = requestsOf(page);
  await page.goto(path);
  await loaded(page);
  return { page, requests };
}

// SLOW(>=2s): six simultaneously open pages follow a listener refresh, two broker periods and
// a claim, ask and answer, each within the corresponding change's deadline.
test("web: every drawn list, pane count, claim, ask, credential and sidebar count stays current without list HTTP", async ({
  browser,
}) => {
  test.setTimeout(100_000);
  const issue = await seedPage();
  const context = await asUser(browser, "alice");
  try {
    const agents = await openPage(context, "/agents");
    const machine = await openPage(context, `/machines/${HOST}`);
    const inbox = await openPage(context, "/");
    const project = await openPage(context, "/projects/CORE/issues");
    const detail = await openPage(context, `/issues/${issue.key}/conversation`);
    const settings = await openPage(context, "/settings");
    const pages = [agents, machine, inbox, project, detail, settings];
    await expect(agentRow(agents.page, initial.session_id)).toBeVisible();
    await expect(machine.page.getByText("1 session · 1 in a pane", { exact: true })).toBeVisible();
    const margin = detail.page.getByRole("complementary", { name: "Review margin", exact: true });
    const olderAsk = margin
      .locator("[data-margin-item]")
      .filter({ hasText: "Already open in the margin?" });
    await expect(olderAsk).toBeVisible();
    const olderAskId = await olderAsk.getAttribute("data-margin-item");
    for (const { page } of pages) await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*1$/);

    const joinedAt = Date.now();
    await setLiveSessions([initial, joined]);
    await expect(agentRow(agents.page, joined.session_id)).toBeVisible({
      timeout: Math.max(1, AGENTS_MS - (Date.now() - joinedAt)),
    });
    await expect(machine.page.getByText("2 sessions · 2 in a pane", { exact: true })).toBeVisible({
      timeout: Math.max(1, AGENTS_MS - (Date.now() - joinedAt)),
    });
    await expect(
      machine.page.locator(`[data-testid="window-pane"][data-agent="${joined.session_id}"]`)
    ).toHaveCount(1);

    const token = await mintAgentToken("web-list-claim", "alice");
    const claimed = Date.now();
    await claimIssue(issue.key, { ...writer(joined.session_id, joined.title), token });
    for (const page of [detail.page, project.page]) {
      await expect(agentIn(page.getByTestId("issue-claim"), joined.session_id)).toHaveAttribute(
        "data-agent-state",
        "running",
        { timeout: Math.max(1, INBOX_MS - (Date.now() - claimed)) }
      );
    }

    const requested = Date.now();
    await setPendingCredentialRequests([
      {
        approve_url: "https://secrets.internal.example/approve/web-request",
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["WEB_LIST_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "web-request",
        requested_at: new Date().toISOString(),
        session: { enrollment: null, request: null },
        state: "pending",
      },
    ]);
    await expect(inbox.page.getByRole("region", { name: "Credential requests" })).toContainText(
      "WEB_LIST_KEY",
      { timeout: Math.max(1, BROKER_MS - (Date.now() - requested)) }
    );
    for (const { page } of pages)
      await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*2$/, {
        timeout: Math.max(1, BROKER_MS - (Date.now() - requested)),
      });
    const decided = Date.now();
    await setPendingCredentialRequests([]);
    await expect(inbox.page.getByText("WEB_LIST_KEY", { exact: true })).toHaveCount(0, {
      timeout: Math.max(1, BROKER_MS - (Date.now() - decided)),
    });
    for (const { page } of pages)
      await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*1$/, {
        timeout: Math.max(1, BROKER_MS - (Date.now() - decided)),
      });

    const asked = Date.now();
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Yes" }], question: "A newly opened live question?" },
      writer(joined.session_id, joined.title)
    );
    await expect(inboxRow(inbox.page, ask.id)).toBeVisible({
      timeout: Math.max(1, INBOX_MS - (Date.now() - asked)),
    });
    await expect(
      agentRow(agents.page, joined.session_id).getByRole("link", {
        name: "Needs you 1",
        exact: true,
      })
    ).toBeVisible({ timeout: Math.max(1, INBOX_MS - (Date.now() - asked)) });
    await expect(
      machine.page
        .locator(`[data-testid="window-pane"][data-agent="${joined.session_id}"]`)
        .getByTestId("window-pane-state")
    ).toHaveAttribute("data-state", "needs-you", {
      timeout: Math.max(1, INBOX_MS - (Date.now() - asked)),
    });
    await expect(project.page.getByRole("link", { name: /Blocked on you.*2/ })).toBeVisible({
      timeout: Math.max(1, INBOX_MS - (Date.now() - asked)),
    });
    await expect(margin).toContainText("A newly opened live question?", {
      timeout: Math.max(1, INBOX_MS - (Date.now() - asked)),
    });
    for (const { page } of pages)
      await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*2$/, {
        timeout: Math.max(1, INBOX_MS - (Date.now() - asked)),
      });
    // Nobody's pointer or focus holds this row in the Inbox when its answer removes it.
    await inbox.page.mouse.move(0, 0);
    const answered = Date.now();
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] });
    await expect(inboxRow(inbox.page, ask.id)).toHaveCount(0, {
      timeout: Math.max(1, INBOX_MS - (Date.now() - answered)),
    });
    await expect(
      agentRow(agents.page, joined.session_id).getByRole("link", {
        name: "Needs you 1",
        exact: true,
      })
    ).toHaveCount(0, { timeout: Math.max(1, INBOX_MS - (Date.now() - answered)) });
    // An unanchored answered ask stays in the Conversation, not the margin's history.
    await expect(
      detail.page.locator(`li[data-turn="ask:${ask.id}"] [data-ask-state-label]`)
    ).toHaveText("Answered", {
      timeout: Math.max(1, INBOX_MS - (Date.now() - answered)),
    });
    await expect
      .poll(
        () =>
          margin.evaluateAll((panels) =>
            panels.map((panel) => ({
              loaded:
                panel.querySelector(
                  '[aria-label="Margin review items"]:not([aria-busy="true"])'
                ) !== null,
              errors: panel.querySelectorAll('[role="alert"]').length,
              items: Array.from(panel.querySelectorAll("[data-margin-item]"), (card) => ({
                id: card.getAttribute("data-margin-item"),
                section: card.getAttribute("data-margin-section"),
              })),
            }))
          ),
        { timeout: Math.max(1, INBOX_MS - (Date.now() - answered)) }
      )
      .toEqual([
        {
          loaded: true,
          errors: 0,
          items: [{ id: olderAskId, section: "needs-you" }],
        },
      ]);
    await expect(
      machine.page
        .locator(`[data-testid="window-pane"][data-agent="${joined.session_id}"]`)
        .getByTestId("window-pane-state")
    ).not.toHaveAttribute("data-state", "needs-you", {
      timeout: Math.max(1, INBOX_MS - (Date.now() - answered)),
    });
    await expect(project.page.getByRole("link", { name: /Blocked on you.*1/ })).toBeVisible({
      timeout: Math.max(1, INBOX_MS - (Date.now() - answered)),
    });
    for (const { page } of pages)
      await expect(sidebarInbox(page)).toHaveText(/^Inbox\s*1$/, {
        timeout: Math.max(1, INBOX_MS - (Date.now() - answered)),
      });
    for (const { requests } of pages)
      expect(requests.filter((url) => LIST_ROUTES.test(url.pathname)).map(String)).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the Inbox's three views load, cross their 15 s hidden grace on the page clock,
// and resume with one delta apiece.
test("web: hiding releases every list view after 15 seconds and showing resumes one delta each", async ({
  browser,
}) => {
  test.setTimeout(45_000);
  const issue = await seedPage();
  const token = await mintAgentToken("hidden-list-claim", "alice");
  await claimIssue(issue.key, { ...writer(initial.session_id, initial.title), token });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    const frames = listFrames(page);
    const events = watchFrameTexts(page);
    const requests = requestsOf(page);
    await page.goto("/");
    await loaded(page);
    await byDeadline(
      "UNKNOWN: the Inbox holds agents and inbox views",
      Date.now(),
      LOAD_MS,
      () =>
        (["agents", "inbox"] as const).map(
          (kind) => frames.of(kind).filter(({ frame }) => frame.type === "snapshot").length
        ),
      (counts) => counts.every((count) => count > 0)
    );
    const subscriptions = new Map<string, LiveClientFrame & { type: "subscribe" }>();
    for (const frame of frames.sockets.sent) {
      if (frame.type === "subscribe" && isListKind(frame.view.kind))
        subscriptions.set(frame.sub, frame);
      if (frame.type === "unsubscribe") subscriptions.delete(frame.sub);
    }
    atLeastOne(subscriptions.size, "the page's list subscriptions before hiding");
    // Showing a sleeping view gives it a new sub id; its kind and scope stay the same.
    const heldViews = new Set(
      [...subscriptions.values()].map((frame) => JSON.stringify(frame.view))
    );
    const sent = frames.sockets.sent.length;
    await setHidden(page, true);
    await page.clock.fastForward(14_000);
    // A frame the page sent during the fast-forward reaches the row as a `framesent` event after
    // the fast-forward answers, within a round trip of the protocol, which 250 ms holds several
    // times over. The page's clock runs on at real speed through the window, and the grace ends
    // 1 s after the 14 s step, so the window closes before a release on time could come.
    await quietFor(
      "no list view unsubscribes before its 15 s hidden grace",
      250,
      () =>
        frames.sockets.sent
          .slice(sent)
          .filter((frame) => frame.type === "unsubscribe" && subscriptions.has(frame.sub)),
      (released) => released.length === 0
    );
    await page.clock.fastForward(6_000);
    // A tab that keeps its views while hidden breaks both claims of this row: it sends no
    // unsubscribe after the grace, and frames of its views reach it while hidden. The first is its
    // own reported check (`expect.soft`), which fails the row without ending it, so the row still
    // makes the moving write below and watches for the frames such a tab takes.
    const release = await byDeadline(
      "each list view unsubscribes after its hidden grace",
      Date.now(),
      INBOX_MS,
      () =>
        frames.sockets.sent
          .slice(sent)
          .filter((frame) => frame.type === "unsubscribe" && subscriptions.has(frame.sub)).length,
      (count) => count === subscriptions.size
    ).then(
      () => "released",
      (error: unknown) => String(error)
    );
    expect.soft(release, "each list view unsubscribes after its hidden grace").toBe("released");
    const hidden = LIST_KINDS.map((kind) => frames.of(kind).length);
    // A visible witness proves a relevant write has actually reached the same Inbox view
    // while this tab is asleep. An empty quiet period alone could miss a live subscription.
    const witness = await context.newPage();
    const witnessFrames = listFrames(witness);
    const witnessRequests = requestsOf(witness);
    await witness.goto("/");
    await byDeadline(
      "UNKNOWN: the visible witness has an Inbox snapshot",
      Date.now(),
      LOAD_MS,
      () => witnessFrames.of("inbox").filter(({ frame }) => frame.type === "snapshot").length,
      (count) => count > 0
    );
    const eventAt = events.length;
    const changed = Date.now();
    const ask = await createAsk(
      issue.key,
      { question: "Written after the hidden grace?" },
      writer(initial.session_id, initial.title)
    );
    await byDeadline(
      "the visible Inbox receives the hidden-period write",
      changed,
      INBOX_MS,
      () => witnessFrames.body("inbox"),
      (body) => body !== undefined && "asks" in body && body.asks.some((row) => row.id === ask.id)
    );
    await byDeadline(
      "the hidden tab's ordinary event feed receives the same write",
      changed,
      INBOX_MS,
      () =>
        events.slice(eventAt).some((text) => {
          const frame = JSON.parse(text) as LiveServerFrame;
          return frame.type === "event" && text.includes(ask.id);
        }),
      Boolean
    );
    // The witness's view and this tab's event feed have both taken the write, and one view of a
    // reader serves each of its subscriptions, so a frame Dispatch sent this tab's view for the
    // write left with the witness's: 1 s covers its way to the tab, which the witness's frame took.
    await quietFor(
      "no list frame reaches the hidden tab after that moving write",
      1_000,
      () => LIST_KINDS.map((kind) => frames.of(kind).length),
      (counts) => counts.every((count, index) => count === hidden[index])
    );
    const shown = frames.sockets.sent.length;
    const shownAt = Date.now();
    await setHidden(page, false);
    await page.clock.runFor(1);
    await byDeadline(
      "each shown view resumes with seq and revisions",
      shownAt,
      INBOX_MS,
      () =>
        frames.sockets.sent
          .slice(shown)
          .filter(
            (frame) => frame.type === "subscribe" && heldViews.has(JSON.stringify(frame.view))
          ),
      (sent) => sent.length === subscriptions.size
    );
    for (const resumed of frames.sockets.sent.slice(shown)) {
      if (
        resumed.type !== "subscribe" ||
        !isListKind(resumed.view.kind) ||
        !heldViews.has(JSON.stringify(resumed.view))
      )
        continue;
      const kind = resumed.view.kind;
      expect(resumed.resume).toHaveProperty("seq");
      expect(resumed.resume).toHaveProperty("revs");
      await byDeadline(
        `one resume delta for ${resumed.sub}`,
        shownAt,
        INBOX_MS,
        () =>
          frames.of(kind).filter((taken) => taken.at >= shownAt && taken.frame.sub === resumed.sub),
        (taken) => taken.length === 1 && taken[0]?.frame.type === "delta"
      );
    }
    await expect(inboxRow(page, ask.id)).toBeVisible({
      timeout: Math.max(1, INBOX_MS - (Date.now() - shownAt)),
    });
    for (const sent of [requests, witnessRequests]) {
      expect(sent.filter((url) => LIST_ROUTES.test(url.pathname)).map(String)).toEqual([]);
    }
    expect(frames.faults).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a routed socket refuses the scoped subscribe on every connection, and 60 s of
// retry/backoff timers run on page.clock after the one HTTP fallback.
test("web: an older server's scoped agents refusal reads states once, not again in 60 seconds", async ({
  browser,
}) => {
  test.setTimeout(45_000);
  const issue = await seedPage();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    const requests = requestsOf(page);
    const reads = await recordWireReads(page);
    const sockets: RoutedSockets = { all: [], open: new Set() };
    // The routed sockets this route has refused on, and how each closed first: by which side,
    // with which code, and whether its refusal came before that close.
    const refusedOn = new Set<WebSocketRoute>();
    const closes = new Map<
      WebSocketRoute,
      { by: "page" | "dispatch"; code: number | undefined; afterRefusal: boolean }
    >();
    let refused = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      const server = routeToDispatch(route, sockets, (by, code) =>
        closes.set(route, { afterRefusal: refusedOn.has(route), by, code })
      );
      route.onMessage((message) => {
        const frame = JSON.parse(String(message)) as LiveClientFrame;
        if (frame.type === "subscribe" && frame.view.kind === "agents" && "query" in frame.view) {
          refused += 1;
          refusedOn.add(route);
          route.send(
            JSON.stringify({
              code: "INVALID_FRAME",
              message: "This build serves no scoped agents view",
              sub: frame.sub,
              type: "error",
            })
          );
        } else server.send(message);
      });
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    await byDeadline(
      "UNKNOWN: the refusal's states fallback",
      Date.now(),
      LOAD_MS,
      () => requests.filter((url) => url.pathname === "/api/v1/agents/states").length,
      (count) => count === 1
    );
    atLeastOne(refused, "routed scoped agents refusals");
    await pauseClock(page);
    await reads.settle(WINDOW_READS);
    const windowStart = requests.length;
    await runTimerWindow(page, reads, sockets, 60_000);
    // `refused` in web/src/api/live-socket.ts: each INVALID_FRAME refusal makes the page close its
    // socket with 4000 and open another after the lost socket's backoff, and each new socket sends
    // the refused view again, which this route refuses again. So every socket but the newest was
    // let go by the page, with 4000, after its refusal; the newest may still be open, or waiting
    // out its backoff after the same close.
    const closed = sockets.all.map((route) => closes.get(route));
    expect(
      closed.length,
      "each refusal closes its socket and the page opens another"
    ).toBeGreaterThan(1);
    const letGo = { afterRefusal: true, by: "page", code: 4000 };
    expect(closed.slice(0, -1), "each socket before the newest").toEqual(
      closed.slice(0, -1).map(() => letGo)
    );
    if (closed.at(-1) !== undefined) expect(closed.at(-1), "the newest socket").toEqual(letGo);
    expect(requests.filter((url) => url.pathname === "/api/v1/agents/states")).toHaveLength(1);
    // An INVALID_FRAME shows an older build, so every other list view reads its route once.
    const otherListReads = requests
      .map((url, index) => ({ index, path: url.pathname }))
      .filter(({ path }) => LIST_ROUTES.test(path) && path !== "/api/v1/agents/states");
    expect(otherListReads.map(({ path }) => path)).toEqual(["/api/v1/credential-requests"]);
    expect(
      otherListReads.filter(({ index }) => index >= windowStart),
      "other list reads inside the 60 s window"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the issue loads and the @ picker mounts and releases its full-list view.
test("web: opening the issue's @ picker holds every session only until the picker closes", async ({
  browser,
}) => {
  test.setTimeout(40_000);
  const issue = await seedPage();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    const requests = requestsOf(page);
    const frames = listFrames(page);
    const sockets = frames.sockets;
    await page.goto(`/issues/${issue.key}/conversation`);
    await loaded(page);
    await byDeadline(
      "UNKNOWN: the issue holds a scoped agents view",
      Date.now(),
      LOAD_MS,
      () => frames.of("agents").filter(({ frame }) => frame.type === "snapshot").length,
      (count) => count > 0
    );
    const scoped = frames
      .of("agents")
      .filter(({ frame }) => frame.type !== "error")
      .at(-1);
    if (scoped === undefined || !("query" in scoped.view))
      throw new Error("no scoped agents frame");
    const opened = sockets.sent.length;
    expect(
      sockets.sent.filter(
        (frame) => frame.type === "subscribe" && frame.view.kind === "agents" && "all" in frame.view
      )
    ).toEqual([]);
    const picker = await openRefPicker(commentField(page), "@");
    await expect(picker.getByRole("option", { name: /^Original worker/ })).toBeVisible();
    const full = sockets.sent
      .filter(
        (frame) => frame.type === "subscribe" && frame.view.kind === "agents" && "all" in frame.view
      )
      .at(-1);
    if (full?.type !== "subscribe")
      throw new Error("UNKNOWN: the @ picker subscribed no full agents view");
    await byDeadline(
      "the full-list reader releases the scoped view",
      Date.now(),
      INBOX_MS,
      () =>
        sockets.sent
          .slice(opened)
          .some((frame) => frame.type === "unsubscribe" && frame.sub === scoped.frame.sub),
      Boolean
    );
    const closing = sockets.sent.length;
    await commentField(page).press("Escape");
    await expect(picker).toHaveCount(0);
    await byDeadline(
      "the picker releases the full agents view",
      Date.now(),
      INBOX_MS,
      () => sockets.sent.some((frame) => frame.type === "unsubscribe" && frame.sub === full.sub),
      Boolean
    );
    await byDeadline(
      "closing the picker resumes the issue's scoped view",
      Date.now(),
      INBOX_MS,
      () =>
        sockets.sent
          .slice(closing)
          .filter(
            (frame) =>
              frame.type === "subscribe" &&
              JSON.stringify(frame.view) === JSON.stringify(scoped.view)
          ),
      (subscribes) =>
        subscribes.length === 1 &&
        subscribes[0]?.type === "subscribe" &&
        subscribes[0].resume !== undefined &&
        "seq" in subscribes[0].resume &&
        "revs" in subscribes[0].resume
    );
    expect(requests.filter((url) => LIST_ROUTES.test(url.pathname)).map(String)).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the issue loads, the @ picker mounts and releases its own full-list view, and the
// party it picks holds the composer's view of every session until the draft is emptied.
test("web: a party picked into the issue's draft holds every session's states until the draft names nobody", async ({
  browser,
}) => {
  test.setTimeout(40_000);
  const issue = await seedPage();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    const requests = requestsOf(page);
    const frames = listFrames(page);
    const sockets = frames.sockets;
    await page.goto(`/issues/${issue.key}/conversation`);
    await loaded(page);
    await byDeadline(
      "UNKNOWN: the issue holds a scoped agents view",
      Date.now(),
      LOAD_MS,
      () => frames.of("agents").filter(({ frame }) => frame.type === "snapshot").length,
      (count) => count > 0
    );
    // The view of every session with `seen` is the picker's own; the one without is the
    // composer's, which only a draft naming a party holds.
    const fullViews = (seen: boolean) =>
      sockets.sent.filter(
        (frame) =>
          frame.type === "subscribe" &&
          frame.view.kind === "agents" &&
          "all" in frame.view &&
          (frame.view.seen === true) === seen
      );
    const released = (sub: string) =>
      sockets.sent.some((frame) => frame.type === "unsubscribe" && frame.sub === sub);
    const field = commentField(page);
    const picker = await openRefPicker(field, "@");
    const option = picker.getByRole("option", { name: /^Original worker/ }).first();
    await expect(option).toBeVisible();
    // `@` alone names nobody: the picker's is the only view of every session the tab holds.
    expect(fullViews(false)).toEqual([]);
    const pickers = fullViews(true).at(-1);
    if (pickers?.type !== "subscribe")
      throw new Error("UNKNOWN: the @ picker subscribed no full agents view");
    await option.click();
    await expect(field).toHaveValue(`[@${initial.title}](dispatch://agent/${initial.session_id})`);
    await expect(picker).toHaveCount(0);
    const held = await byDeadline(
      "the picked party holds the composer's view of every session",
      Date.now(),
      INBOX_MS,
      () => fullViews(false).at(-1),
      (frame) => frame !== undefined
    );
    if (held?.type !== "subscribe") throw new Error("no subscribe of the composer's view");
    await byDeadline(
      "the closed picker releases its own view of every session",
      Date.now(),
      INBOX_MS,
      () => released(pickers.sub),
      Boolean
    );
    // A release the picker's close set off runs in the commit that unmounts the picker, its
    // effects and the microtask after them, all within a frame of the picker's own release, which
    // the row has seen: 1 s holds that and the `framesent` event's way to the row many times over.
    await quietFor(
      "the draft naming the party keeps the composer's view of every session after the picker",
      1_000,
      () => released(held.sub),
      (gone) => !gone
    );
    await field.fill("");
    await byDeadline(
      "the emptied draft releases the composer's view of every session",
      Date.now(),
      INBOX_MS,
      () => released(held.sub),
      Boolean
    );
    expect(requests.filter((url) => LIST_ROUTES.test(url.pathname)).map(String)).toEqual([]);
  } finally {
    await context.close();
  }
});
