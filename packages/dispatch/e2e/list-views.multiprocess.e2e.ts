/** @stack real list cursors cross two Dispatch processes sharing Postgres: resumes, subscription
 *  sequence numbers, ownerless event marks, shared roster age and credential decision notifications */
import type { DeliveryLiveBody, InboxLiveBody } from "@legion/contracts";

import { setSessionState } from "./agents";
import {
  baseUrl,
  createAgentMessage,
  dismissCredentialRequest,
  getCredentialPending,
  getInbox,
  patchIssue,
  replyToMessageDelivery,
  rotateLiveSockets,
  setListSettings,
} from "./api";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import {
  agentsBody,
  allAgentsPage,
  atLeastOne,
  byDeadline,
  LIST_COUNTERS,
  LIST_KINDS,
  type ListFrame,
  type ListFrames,
  type ListGapSources,
  type ListKind,
  listFrames,
  listGapSocket,
  listMetrics,
  listRequests,
  moveListGapSources,
  pageErrors,
  quietFor,
  readerReads,
  reportedListViews,
  seedListGapSources,
  statesRoute,
  untilFrame,
} from "./list-views";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import type { ProxiedSocket } from "./round-robin-proxy";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

const LOAD_MS = 30_000;
/** How long B's broker reader waits from one read's start to its next when no decision asks for
 *  one sooner: `credentialBrokerPeriod` in `internal/dispatch/api/live_list_credentials.go`. */
const BROKER_PERIOD_MS = 15_000;
const DELAY: Record<ListKind, number> = {
  agents: 10_000,
  credential_requests: 3_000,
  inbox: 5_000,
};

test.beforeEach(async () => {
  const reset = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(reset.status, "the round-robin proxy's log reset").toBe(204);
});

interface Tab {
  context: BrowserContext;
  page: Page;
  frames: ListFrames;
  errors: readonly string[];
}

async function openTab(
  browser: Browser,
  path = "/",
  process?: DispatchProcess,
  prepare?: (page: Page) => Promise<void>
): Promise<Tab> {
  const context = await asUser(browser, "alice");
  if (process !== undefined)
    await context.addCookies([{ name: processPinCookie, value: process, url: baseUrl }]);
  const page = await context.newPage();
  const frames = listFrames(page);
  const errors = pageErrors(page);
  await prepare?.(page);
  await page.goto(path);
  return { context, errors, frames, page };
}

function inboxBody(body: DeliveryLiveBody): InboxLiveBody {
  if (!("asks" in body)) throw new Error("no inbox body");
  return body;
}

async function snapshot(tab: Tab, kind: ListKind) {
  const first = await byDeadline(
    `the ${kind} snapshot`,
    Date.now(),
    LOAD_MS,
    () => tab.frames.of(kind)[0],
    (frame) => frame !== undefined
  );
  if (first === undefined || first.frame.type !== "snapshot")
    throw new Error(`UNKNOWN: no ${kind} snapshot: ${JSON.stringify(first)}`);
  expect(first.frame.seq).toBe("1");
  return first;
}

/** Every captured list cursor is subscription-local; event log positions belong only to events. */
function ordered(frames: readonly ListFrame[]) {
  atLeastOne(frames.length, "recorded list frames");
  let seq = 0;
  for (const { frame } of frames) {
    expect(frame.type).not.toBe("error");
    if (frame.type === "error") throw new Error(frame.message);
    expect(Number(frame.seq)).toBe(seq + 1);
    seq = Number(frame.seq);
    for (const key of ["event_id", "owner_seq", "owner_sequence", "since"])
      expect(frame).not.toHaveProperty(key);
    if (frame.type === "snapshot") expect(frame.changed_at).toBeNull();
  }
}

async function liveSockets(): Promise<ProxiedSocket[]> {
  const response = await fetch(new URL("/_proxy/sockets", baseUrl));
  expect(response.status).toBe(200);
  const sockets: ProxiedSocket[] = await response.json();
  return sockets.filter((socket) => new URL(socket.path, baseUrl).pathname === "/ws/live");
}

async function changed(
  tab: Tab,
  sources: ListGapSources,
  from: number,
  title: string,
  removed: string
) {
  await Promise.all(
    LIST_KINDS.map((kind) =>
      untilFrame(tab.frames, kind, `${kind} gets the moved row`, from, DELAY[kind], (body) =>
        kind === "agents"
          ? agentsBody(body).agents.some((row) => row.title === title)
          : kind === "inbox"
            ? inboxBody(body).asks.some(
                (row) => row.id === sources.ask.id && row.issue?.title === title
              )
            : "pending" in body && !body.pending?.some((row) => row.record_id === removed)
      )
    )
  );
}

// Three deltas on A, a closed-socket write on A and one resume delta on B.
// SLOW(>=2s): three observed changes per kind, then a real cross-process rotation.
test("cursor: resume on the other process", async ({ browser }) => {
  test.setTimeout(110_000);
  const sources = await seedListGapSources();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const tab = { context, page, frames: listFrames(page), errors: pageErrors(page) };
    const requests = listRequests(page);
    const wire = await listGapSocket(page, { kind: "legion_issue", issue: sources.issue.key });
    await page.goto("/");
    for (const kind of LIST_KINDS) await snapshot(tab, kind);
    const firstProcess = (await liveSockets())[0]?.upstream;
    expect(firstProcess).toBe("a");
    for (let round = 0; round < 3; round += 1) {
      const from = Date.now();
      const moved = await moveListGapSources(sources, round, "a");
      await changed(tab, sources, from, moved.title, moved.removed);
    }
    for (const kind of LIST_KINDS) {
      const frames = tab.frames.of(kind);
      expect(frames.filter((frame) => frame.frame.type === "delta").length).toBeGreaterThanOrEqual(
        3
      );
      ordered(frames);
    }
    const sentBefore = wire.sent.length;
    wire.hold();
    await rotateLiveSockets({ process: "a" });
    await byDeadline(
      "the socket is closed before the write",
      Date.now(),
      LOAD_MS,
      wire.blocked,
      Boolean
    );
    const moved = await moveListGapSources(sources, 3, "a");
    const before = Object.fromEntries(LIST_KINDS.map((kind) => [kind, tab.frames.of(kind).length]));
    const resumed = Date.now();
    wire.release();
    await changed(tab, sources, resumed, moved.title, moved.removed);
    expect((await liveSockets()).map((socket) => socket.upstream)).toEqual(["a", "b"]);
    for (const kind of LIST_KINDS) {
      const subscribe = wire.sent
        .slice(sentBefore)
        .find((frame) => frame.type === "subscribe" && frame.view.kind === kind);
      expect(subscribe).toHaveProperty("resume.seq");
      expect(subscribe).toHaveProperty("resume.revs");
      expect(subscribe).not.toHaveProperty("resume.since");
      const answers = tab.frames.of(kind).slice(before[kind]);
      expect(answers).toHaveLength(1);
      const answer = answers[0]?.frame;
      expect(answer?.type).toBe("delta");
      if (
        subscribe?.type !== "subscribe" ||
        subscribe.resume === undefined ||
        !("seq" in subscribe.resume) ||
        answer?.type !== "delta"
      )
        throw new Error("no list resume delta");
      expect(Number(answer.seq)).toBe(Number(subscribe.resume.seq) + 1);
      if (kind === "agents")
        expect(answer.items.agents?.upsert.map((row) => row.session_id)).toEqual([
          sources.sessions[0]?.session_id,
        ]);
      else if (kind === "inbox")
        expect(answer.items.asks?.upsert.map((row) => row.id)).toEqual([sources.ask.id]);
      else expect(answer.items.pending?.remove).toEqual([moved.removed]);
      ordered(tab.frames.of(kind));
    }
    const agents = agentsBody(tab.frames.body("agents"));
    const query = new URLSearchParams([["id", "list-gap-sender"]]).toString();
    expect(agents.agents).toEqual(await statesRoute(page, query));
    const inbox = tab.frames.body("inbox");
    if (inbox === undefined) throw new Error("UNKNOWN: the tab holds no inbox body");
    expect(inboxBody(inbox).asks).toEqual(await getInbox({ headers: { "Dispatch-Trees": "1" } }));
    const credentials = tab.frames.body("credential_requests");
    if (credentials === undefined || !("pending" in credentials))
      throw new Error("UNKNOWN: the tab holds no credential_requests body");
    expect(credentials.pending).toEqual((await getCredentialPending())?.pending);
    expect(requests).toEqual([]);
    expect(tab.frames.faults).toEqual([]);
    expect(tab.errors).toEqual([]);
  } finally {
    await context.close();
  }
});

// A second subscriber shares the read, but never the first tab's seq.
// SLOW(>=2s): three Inbox deltas before the second tab opens, and two more after it subscribes.
test("cursor: shared view", async ({ browser }) => {
  test.setTimeout(70_000);
  const sources = await seedListGapSources();
  const first = await openTab(browser, "/", "a");
  let second: Tab | undefined;
  try {
    await snapshot(first, "inbox");
    for (let n = 0; n < 3; n += 1) {
      const from = Date.now();
      const title = `Before second tab ${n}`;
      await patchIssue(sources.issue.key, { title }, { process: "a" });
      await untilFrame(first.frames, "inbox", title, from, 5_000, (body) =>
        inboxBody(body).asks.some((row) => row.issue?.title === title)
      );
    }
    second = await openTab(browser, "/", "a");
    expect((await snapshot(second, "inbox")).frame).toMatchObject({ type: "snapshot", seq: "1" });
    for (let n = 0; n < 2; n += 1) {
      const from = Date.now();
      const title = `Both tabs ${n}`;
      await patchIssue(sources.issue.key, { title }, { process: "a" });
      for (const tab of [first, second])
        await untilFrame(tab.frames, "inbox", title, from, 5_000, (body) =>
          inboxBody(body).asks.some((row) => row.issue?.title === title)
        );
    }
    for (const tab of [first, second]) {
      ordered(tab.frames.of("inbox"));
      expect(tab.frames.faults).toEqual([]);
      expect(tab.errors).toEqual([]);
    }
    expect((await liveSockets()).map((socket) => socket.upstream)).toEqual(["a", "a"]);
  } finally {
    await second?.context.close();
    await first.context.close();
  }
});

// The event has no owner sequence, but still advances the sender's seen map.
// SLOW(>=2s): a real session message commits and its last_activity mark reaches the seen view.
test("cursor: ownerless event", async ({ browser }) => {
  test.setTimeout(55_000);
  await seedListGapSources();
  const message = await createAgentMessage(
    "list-gap-sender",
    {
      body: "Can the session answer without an issue?",
      delivery: "btw",
    },
    { process: "a" }
  );
  const tab = await openTab(browser, "/agents", "b");
  try {
    await snapshot(tab, "agents");
    const sender = "list-gap-sender";
    const previous = agentsBody(tab.frames.body("agents")).last_activity[sender];
    const from = Date.now();
    const reply = await replyToMessageDelivery(
      message.id,
      {
        attempt: 1,
        body: "An ownerless session answer still marks its writer.",
      },
      { id: sender, kind: "session" },
      { process: "a" }
    );
    if (!("id" in reply)) throw new Error("the direct delivery returned no reply message");
    const logged = await byDeadline(
      "the event log carries the real direct-delivery answer",
      from,
      5_000,
      () =>
        tab.frames.events.find(
          (frame) => frame.event.type === "message.answered" && frame.event.payload.id === reply.id
        ),
      (frame) => frame !== undefined
    );
    if (logged === undefined || logged.event.type !== "message.answered") {
      throw new Error("UNKNOWN: the event log carried no message.answered for the reply");
    }
    expect(logged.event.actor).toMatchObject({ id: sender, kind: "session" });
    expect(logged.event.issue_key).toBeNull();
    expect(logged.event.payload.issue_key ?? null).toBeNull();
    // The server preserves the original session target. This is an ownerless reply, not a
    // claim that a second, distinct session sent or received this answer.
    expect(logged.event.payload.target).toBe(`session:${sender}`);
    expect(logged.event.seq).toBe(0);
    await untilFrame(
      tab.frames,
      "agents",
      "the ownerless sender's activity arrives",
      from,
      5_000,
      (body) =>
        agentsBody(body).last_activity[sender] === logged.event.created_at &&
        agentsBody(body).last_activity[sender] !== previous
    );
    ordered(tab.frames.of("agents"));
    expect(tab.frames.faults).toEqual([]);
    expect(tab.errors).toEqual([]);
  } finally {
    await tab.context.close();
  }
});

// B starts four seconds behind A; each process records the stored answer's age.
// SLOW(>=2s): ten state changes at the check's seven-second cadence, with two real server refreshers.
test("roster: two processes", async ({ browser }) => {
  test.setTimeout(150_000);
  await setListSettings({ roster_stored: true }, { process: "a" });
  await setListSettings({ roster_stored: true }, { process: "b" });
  const sources = await seedListGapSources();
  const allPage = await allAgentsPage("list-gap-sender");
  const secondReady = Promise.withResolvers<void>();
  // Load B before A starts the clock; only B's upstream socket waits. Page load time must not
  // move its refresher to the same phase as A and hide the fixed-period negative control.
  const second = await openTab(browser, allPage, "b", (page) =>
    page.routeWebSocket(isLiveSocketUrl, async (route) => {
      await secondReady.promise;
      connect(route);
    })
  );
  const first = await openTab(browser, allPage, "a");
  try {
    await snapshot(first, "agents");
    const firstFrames = first.frames.of("agents").length;
    await quietFor(
      "A's roster stays unchanged before B subscribes four seconds later",
      4_000,
      () => first.frames.of("agents").length,
      (count) => count === firstFrames
    );
    secondReady.resolve();
    await snapshot(second, "agents");
    const before = { a: await listMetrics("a"), b: await listMetrics("b") };
    for (let n = 0; n < 10; n += 1) {
      const from = Date.now();
      const state = n % 2 === 0 ? "unresponsive" : "live";
      await setSessionState("list-gap-sender", state);
      for (const tab of [first, second])
        await untilFrame(
          tab.frames,
          "agents",
          `state ${n} on both processes`,
          from,
          10_000,
          (body) =>
            agentsBody(body).agents.find(
              (row) => row.session_id === sources.sessions[0]?.session_id
            )?.state === state
        );
      await quietFor(
        "no refresher reads a stored answer between one and 4.5 seconds old",
        Math.max(0, 7_000 - (Date.now() - from)),
        async () => ({ a: await listMetrics("a"), b: await listMetrics("b") }),
        (now) =>
          (["a", "b"] as const).every(
            (process) =>
              now[process].count(LIST_COUNTERS.rosterReads, { age: "between" }) ===
              before[process].count(LIST_COUNTERS.rosterReads, { age: "between" })
          )
      );
    }
    for (const process of ["a", "b"] as const) {
      const after = await listMetrics(process);
      expect(
        after.count(LIST_COUNTERS.rosterReads, { age: "between" }) -
          before[process].count(LIST_COUNTERS.rosterReads, { age: "between" })
      ).toBe(0);
      expect(
        after.count(LIST_COUNTERS.rosterReads, { age: "none" }) -
          before[process].count(LIST_COUNTERS.rosterReads, { age: "none" }),
        `no refresher read on ${process} finds no stored answer`
      ).toBe(0);
      atLeastOne(
        after.count(LIST_COUNTERS.rosterReads, { age: "due" }) +
          after.count(LIST_COUNTERS.rosterReads, { age: "fresh" }) -
          before[process].count(LIST_COUNTERS.rosterReads, { age: "due" }) -
          before[process].count(LIST_COUNTERS.rosterReads, { age: "fresh" }),
        `${process}'s refresher reads with an admissible stored age`
      );
    }
    expect((await liveSockets()).map((socket) => socket.upstream)).toEqual(["a", "b"]);
  } finally {
    secondReady.resolve();
    await second.context.close();
    await first.context.close();
  }
});

// A's dismissal through Dispatch must notify the broker view held on B. B's broker reader reads
// the broker as the login's first view there starts, then a period after each read began
// (`credentialBrokerPeriod`), so a read on B within a second of A's answer is the notification's
// only while that second ends inside a period of the read before it. The read the view's start
// makes is that read, and the row dismisses right after it rather than waiting out a period for
// the next one.
// SLOW(>=2s): a page load on B, then a cross-process notification.
test("credentials: dismissal on the other process", async ({ browser }) => {
  test.setTimeout(65_000);
  const sources = await seedListGapSources();
  const count = () =>
    readerReads("credential_requests", "broker", { counted: true, process: "b" });
  let anchor = Date.now();
  const before = await count();
  const tab = await openTab(browser, "/", "b");
  try {
    await snapshot(tab, "credential_requests");
    // A view an earlier row left on B can still hold its reader, which then reads at its next
    // period rather than at this view's start: either read began after `anchor`.
    let periodic = await byDeadline(
      "B read the broker since the tab opened",
      Date.now(),
      BROKER_PERIOD_MS + 5_000,
      count,
      (now) => now > before,
      100
    );
    if (Date.now() - anchor > BROKER_PERIOD_MS - 4_000) {
      // The page loaded slowly enough that the read may be most of a period old: the next one,
      // which the reader's own timer starts, is the row's anchor instead.
      anchor = Date.now();
      const read = periodic;
      periodic = await byDeadline(
        "B's periodic broker read just ran",
        anchor,
        BROKER_PERIOD_MS + 5_000,
        count,
        (now) => now > read,
        100
      );
    }
    const from = Date.now();
    await dismissCredentialRequest(sources.requests[0]?.record_id ?? "", { process: "a" });
    const answered = Date.now();
    const [, after] = await Promise.all([
      untilFrame(
        tab.frames,
        "credential_requests",
        "A's dismissal leaves B's view within three seconds",
        from,
        3_000,
        (body) =>
          "pending" in body &&
          !body.pending?.some((row) => row.record_id === sources.requests[0]?.record_id)
      ),
      byDeadline(
        "B reads the broker within a second of A's answer",
        answered,
        1_000,
        count,
        (now) => now > periodic
      ),
    ]);
    expect(after).toBe(periodic + 1);
    expect(
      answered + 1_000 - anchor,
      "A's answer and the second after it end before B's next periodic read could begin"
    ).toBeLessThan(BROKER_PERIOD_MS);
    expect((await liveSockets()).map((socket) => socket.upstream)).toEqual(["b"]);
    await byDeadline(
      "the credential projection on B applies the removal",
      from,
      3_000,
      () => reportedListViews(tab.page),
      (views) => views.credential_requests?.projected === 4
    );
    expect(tab.frames.faults).toEqual([]);
    expect(tab.errors).toEqual([]);
  } finally {
    await tab.context.close();
  }
});
