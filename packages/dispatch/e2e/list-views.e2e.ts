/** @stack real the server's three list views: roster refreshes, broker reads, Inbox marks and
 *  cross-kind socket resumes, observed through real frames, projections and /metrics */
import { randomUUID } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";
import type {
  AgentsLiveBody,
  CredentialRequestsLiveBody,
  DeliveryLiveBody,
  InboxLiveBody,
  LiveServerFrame,
} from "@legion/contracts";

import type { Ask, InboxRow, Issue } from "../web/src/api/types";
import {
  type FakeSession,
  setListsState,
  setLiveSessions,
  setSessionLastSeen,
  setSessionState,
} from "./agents";
import {
  accessHook,
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  disconnectLiveSockets,
  dismissCredentialRequest,
  editArtifact,
  editAsk,
  eventHold,
  getAsk,
  getCredentialPending,
  getInbox,
  getListEventMarks,
  holdEventWrite,
  listAgents,
  patchIssue,
  putProjectDefaultAssignee,
  releaseEventWrite,
  rotateLiveSockets,
  setListSettings,
  snoozeAsk,
} from "./api";
import type { FakePendingRequest } from "./fake-broker";
import {
  brokerMoment,
  failPendingReads,
  setPendingCredentialRequests,
} from "./fake-broker-helpers";
import { inboxRow } from "./inbox-pane";
import { OTHER_SESSION, THREAD_SESSION } from "./inbox-threads";
import {
  agentsBody,
  allAgentsPage,
  atLeastOne,
  byDeadline,
  LIST_COUNTERS,
  type ListFrame,
  type ListFrames,
  type ListKind,
  listFrames,
  listGapSocket,
  listMetrics,
  listRequests,
  moveListGapSources,
  pageErrors,
  personReader,
  quietFor,
  reportedListViews,
  seedListGapSources,
  statesRoute,
  untilFrame,
} from "./list-views";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { expandedComment } from "./reference-surfaces";
import { sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Page,
  test,
  type WebSocketRoute,
} from "./test";
import { asUser } from "./users";

/**
 * dispatch://INFRA-7334: the browser rows of the `credential_requests` and `inbox` list views, one
 * test for each row the Verification document names in `c-list-views`, `c-credential-source` and
 * `c-inbox-source`, each asserting the Pass of its step. Every step waits on a frame the tab's
 * live socket took (`listFrames`) or a count `/metrics` gives (`listMetrics`), with a deadline
 * counted from the write it waits on: the kind's delay, 20 s for a change on the broker, 3 s for a
 * decision through Dispatch and 5 s for a write that moves an Inbox row. A step whose claim is that
 * nothing comes watches for a window named where it is used. A held write and the row's other
 * writes are on different issues, since a held write holds its issue's lock.
 *
 * The rows carry no `@pr`: the pull-request lane's real-stack share is full
 * (e2e/__tests__/pull-request-lane.test.ts), so they gate `main` on the full lane.
 */

/** The longest a change on the broker takes to reach a credential_requests view: its broker reader
 *  reads every 15 s, and R3 gives it 20 s. */
const BROKER_DELAY_MS = 20_000;
/** The longest a decision through Dispatch takes to reach the view (R3). */
const DECISION_DELAY_MS = 3_000;
/** The longest a write that moves an Inbox row takes to reach the view (R4). */
const INBOX_DELAY_MS = 5_000;
/** The longest a page takes to load and its view to send its snapshot. */
const LOAD_MS = 30_000;
/** How long a step watches for a read that must not come: a marked inbox view reads no later than
 *  2 s after its first mark and no sooner than 2 s after its last read began, so a read a mark
 *  made starts within 2 s of the write, and ends well inside the 2 s more this leaves it. */
const NO_READ_WINDOW_MS = 4_000;

/** The session every ask a row opens is asked by. */
const asker = {
  actor: { id: THREAD_SESSION.session_id, kind: "session" as const },
  as: "agent" as const,
};

/** A tab of one reader's, with every list frame and page error it took since it loaded. */
interface ReaderTab {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly frames: ListFrames;
  readonly errors: readonly string[];
}

/** Opens `path` in a tab of `login`'s, recording its list frames and its errors from the load. A
 *  tab opened in `context` shares that context's cookie, and so its reader. */
async function openTab(
  context: BrowserContext,
  path = "/",
  prepare?: (page: Page) => Promise<void>
): Promise<Omit<ReaderTab, "context">> {
  const page = await context.newPage();
  const frames = listFrames(page);
  const errors = pageErrors(page);
  await prepare?.(page);
  await page.goto(path);
  return { errors, frames, page };
}

async function openReader(
  browser: Browser,
  login: string,
  path = "/",
  prepare?: (page: Page) => Promise<void>
): Promise<ReaderTab> {
  const context = await asUser(browser, login);
  return { context, ...(await openTab(context, path, prepare)) };
}

/** The first frame of `kind` the tab took, once it has come. */
async function firstFrame(frames: ListFrames, kind: ListKind, from: number): Promise<ListFrame> {
  const [first] = await byDeadline(
    `the ${kind} view's first frame`,
    from,
    LOAD_MS,
    () => frames.of(kind),
    (taken) => taken.length > 0
  );
  if (first === undefined) throw new Error(`no ${kind} frame`);
  return first;
}

/** The snapshot `kind`'s view answered the tab's load with. */
async function snapshotOf(frames: ListFrames, kind: ListKind, from: number): Promise<ListFrame> {
  const first = await firstFrame(frames, kind, from);
  expect(first.frame.type, `the ${kind} view's first frame`).toBe("snapshot");
  return first;
}

/** A credential_requests view's body. */
function credentialBody(body: DeliveryLiveBody | undefined): CredentialRequestsLiveBody {
  if (body === undefined || !("broker" in body)) throw new Error("no credential_requests body");
  return body;
}

/** An inbox view's body. */
function inboxBody(body: DeliveryLiveBody | undefined): InboxLiveBody {
  if (body === undefined || !("asks" in body)) throw new Error("no inbox body");
  return body;
}

/** The record ids a credential_requests body lists, in its order. */
function recordIds(body: DeliveryLiveBody | undefined): string[] {
  return (credentialBody(body).pending ?? []).map((row) => row.record_id);
}

/** The ask ids an inbox body lists, in its order. */
function askIds(body: DeliveryLiveBody | undefined): string[] {
  return inboxBody(body).asks.map((row) => row.id);
}

/** The row of ask `id` in an inbox body, if it lists one. */
function askRow(body: DeliveryLiveBody | undefined, id: string): InboxRow | undefined {
  return inboxBody(body).asks.find((row) => row.id === id);
}

/** The Inbox as the route answers it to `login`'s browser, display trees on, as the view reads
 *  it. */
function inboxRoute(login = "alice"): Promise<InboxRow[]> {
  return getInbox({ headers: { "Dispatch-Trees": "1" }, login });
}

/** The count of reads of `kind`'s rows from `source` for `login`'s views on the process. */
async function readerReads(
  kind: ListKind,
  source: "broker" | "database",
  login = "alice"
): Promise<number> {
  return (await listMetrics()).count(LIST_COUNTERS.readerReads, {
    kind,
    reader: personReader(login),
    source,
  });
}

/** Waits, after a write begun at `wrote`, for the frame that brings the tab's inbox view to equal
 *  a fresh `route` read, and for the page to have applied that frame: it reports that frame's
 *  seq, and its body and the Inbox read it projects that body into hold as many rows as the view.
 *  A routed socket's raw frame event can precede delivery to the page, so the recorded body alone
 *  is not enough; and a page that lost a delta and applied a later one reports the later seq with
 *  rows missing, so the seq alone is not enough either. The rows are those the recorded body
 *  holds, which a bounded view cuts, not the route's. The route is read only once the latest
 *  frame is one the predicate can take - a frame, not an error, heard since `wrote` and applied
 *  by the page - so a wait for the view's next read costs no route read per poll. */
async function untilViewIsRoute(
  reader: ReaderTab,
  what: string,
  wrote: number,
  route: () => Promise<InboxRow[]>,
  rows: (body: InboxLiveBody, route: InboxRow[]) => boolean = (body, read) =>
    body.total === read.length && isDeepStrictEqual(body.asks, read)
): Promise<ListFrame> {
  const { last } = await byDeadline(
    what,
    wrote,
    INBOX_DELAY_MS,
    async () => {
      const applied = (await reportedListViews(reader.page)).inbox;
      const last = reader.frames.of("inbox").at(-1);
      const body = last?.body;
      const held = body !== undefined && "asks" in body ? body.asks.length : undefined;
      const current =
        last !== undefined &&
        last.frame.type !== "error" &&
        applied?.seq === Number(last.frame.seq) &&
        last.at >= wrote &&
        last.at - wrote <= INBOX_DELAY_MS;
      // What the page reports and the rows the view holds lead what a failure prints, which it
      // cuts at 600 characters.
      return { applied, held, current, last, read: current ? await route() : undefined };
    },
    ({ applied, held, current, last, read }) =>
      current &&
      last !== undefined &&
      read !== undefined &&
      rows(inboxBody(last.body), read) &&
      applied !== undefined &&
      applied.rows === held &&
      applied.projected === held
  );
  if (last === undefined) throw new Error(`${what}: no frame`);
  return last;
}

/** Each delta the tab took after `snapshot`, checked to carry the next `seq`: one more than the
 *  frame before it. */
function deltasAfter(frames: readonly ListFrame[], snapshot: ListFrame): ListFrame[] {
  const after = frames.slice(frames.indexOf(snapshot) + 1);
  let seq = Number(snapshot.frame.type === "error" ? 0 : snapshot.frame.seq);
  for (const taken of after) {
    expect(taken.frame.type, "every frame after the snapshot").toBe("delta");
    if (taken.frame.type !== "delta") continue;
    expect(Number(taken.frame.seq), "each delta's seq: one more than the frame before").toBe(
      seq + 1
    );
    seq = Number(taken.frame.seq);
  }
  return after;
}

/** A credential request for alice, asked `minutesAgo` minutes before the row began, written as
 *  the broker writes its rows (`brokerMoment`), so the view's copy reads as the route relays it:
 *  pending until an hour from now, or expired with a deadline a minute after it was asked. */
const began = Date.now();
function credentialRequest(
  id: string,
  minutesAgo: number,
  state: "pending" | "expired" = "pending"
): FakePendingRequest {
  const asked = began - minutesAgo * 60_000;
  return {
    approve_url: `https://secrets.internal.example/approve/${id}`,
    approver: "alice",
    dispatch_scopes: null,
    expires_at: brokerMoment(state === "expired" ? asked + 60_000 : began + 3_600_000),
    identifiers: [`${id.toUpperCase().replaceAll("-", "_")}_KEY`],
    kind: "agent_secret",
    reason: "",
    record_id: id,
    requested_at: brokerMoment(asked),
    session: { enrollment: null, request: null },
    state,
  };
}

/** Seeds `rows` on the fake broker newest first, as the broker orders each state's rows, so the
 *  route relays them in the view's order. */
function seedCredentialRequests(rows: readonly FakePendingRequest[]): Promise<void> {
  return setPendingCredentialRequests(
    [...rows].sort((a, b) => Date.parse(b.requested_at) - Date.parse(a.requested_at))
  );
}

/** The issue `title` in `project`, past the near-copy check. */
function issue(project: string, title: string, extra: { parent?: string; priority?: number } = {}) {
  return createIssue({ force: true, project, title, ...extra });
}

/** The `n`th of `items`, which the row seeded. */
function nth<T>(items: readonly T[], n: number): T {
  const item = items[n];
  if (item === undefined) throw new Error(`the row seeded no item ${n}`);
  return item;
}

/** Drains setup's marks before counting reads. The snapshot can race the relay taking older setup
 * events. A write made after it must return as a changed row before the baseline. */
async function inboxBaseline(
  views: readonly ListFrames[],
  key: string,
  login = "alice"
): Promise<void> {
  const wrote = Date.now();
  const title = "Ready for the measured writes";
  await patchIssue(key, { title }, { login });
  await Promise.all(
    views.map((frames) =>
      untilFrame(
        frames,
        "inbox",
        "the setup's event barrier reaches the view",
        wrote,
        INBOX_DELAY_MS,
        (body) =>
          inboxBody(body).asks.some((row) => row.issue?.key === key && row.issue.title === title)
      )
    )
  );
}

/** Before a write must supply its own mark, observe the setup barrier's ordered event and actual
 * mark handoff, then drain any read a setup mark left pending. A frame alone proves neither:
 * a read already scheduled by the intake can include a write before that write's mark arrives. */
async function inboxCaughtUp(reader: ReaderTab, key: string, login = "alice"): Promise<void> {
  const began = Date.now();
  await inboxBaseline([reader.frames], key, login);
  const event = await sql(`
    select id::text from events
    where issue_key = ${sqlLiteral(key)} and type = 'issue.updated'
      and payload->'changed' @> '["title"]'::jsonb
    order by id desc limit 1
  `);
  expect(event, "the setup barrier's committed title event").toMatch(/^[1-9]\d*$/);
  await byDeadline(
    "the setup barrier passes the ordered event feed and the inbox mark intake",
    began,
    LOAD_MS,
    async () => {
      const marks = await getListEventMarks({ reader: personReader(login), kind: "inbox" });
      if (marks.events === null) throw new Error("UNKNOWN: the inbox's mark log is null");
      return {
        ordered: reader.frames.events.some((frame) => frame.id === event),
        handed: marks.events.includes(event),
      };
    },
    ({ ordered, handed }) => ordered && handed
  );
  // A baseline of the /metrics read counter rather than a page state: whichever instant it is
  // taken at, a later count that differs only restarts the quiet window the drain below measures.
  let reads = atLeastOne(await readerReads("inbox", "database", login), "setup inbox reads");
  let unchangedSince = Date.now();
  await byDeadline(
    "the inbox drains setup reads before the measured write",
    began,
    LOAD_MS,
    async () => {
      // One sample of the counter per poll: byDeadline asks again every 50 ms, and a sample that
      // differs restarts the quiet window rather than ending the step.
      const current = await readerReads("inbox", "database", login);
      if (current !== reads) {
        reads = current;
        unchangedSince = Date.now();
      }
      return { reads: current, unchangedFor: Date.now() - unchangedSince };
    },
    ({ unchangedFor }) => unchangedFor >= NO_READ_WINDOW_MS
  );
}

/** The contract's common source fixture: twenty listener sessions and five broker requests. */
async function seedContractSources(): Promise<FakePendingRequest[]> {
  await setLiveSessions(
    Array.from({ length: 20 }, (_, n) => ({
      session_id: randomUUID(),
      title: `Contract session ${n + 1}`,
      roles: [],
    }))
  );
  const requests = [1, 2, 3, 4, 5].map((n) => credentialRequest(`standing-${n}`, n));
  await seedCredentialRequests(requests);
  return requests;
}

// ---------------------------------------------------------------------------------------------
// c-list-views
// ---------------------------------------------------------------------------------------------

// c-list-views, the credential_requests row: the snapshot is keyed by record_id (step 1); thirty
// writes on the broker - each pair a new request seeded and the one before dismissed through
// Dispatch, which reads the broker at once - come as deltas, each the next seq, which the page
// applies with no error (step 2); within 20 s of the last write the view equals the route
// (step 3); and the page's `credential-pending` read holds the 5 rows (step 4).
// SLOW(>=2s): thirty writes, each dismissal waited for until its read reaches the view.
test("contract: credential_requests", async ({ browser }) => {
  test.setTimeout(150_000);
  const base = await seedContractSources();
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "credential_requests", loaded);
    if (snapshot.frame.type !== "snapshot") throw new Error("no snapshot");
    expect(snapshot.frame.seq).toBe("1");
    atLeastOne(
      credentialBody(snapshot.frame.body).pending?.length ?? 0,
      "the contract's credential snapshot rows"
    );
    expect(credentialBody(snapshot.frame.body).total).toBe(5);
    expect(Object.keys(snapshot.frame.revs.items.pending ?? {}).sort()).toEqual(
      base.map((row) => row.record_id).sort()
    );
    for (const revision of Object.values(snapshot.frame.revs.items.pending ?? {})) {
      expect(revision, "a revision for each record_id").toMatch(/^[0-9a-f]{16}$/);
    }

    // Fifteen expired requests, each listed beside the standing five, then dismissed through
    // Dispatch while the broker lists the next one too, so each dismissal's read sends a delta.
    const lapsed = Array.from({ length: 15 }, (_, n) =>
      credentialRequest(`lapsed-${n + 1}`, 100 + n, "expired")
    );
    let writes = 0;
    let lastWrite = 0;
    await seedCredentialRequests([...base, ...lapsed.slice(0, 1)]);
    writes += 1;
    for (const [n, gone] of lapsed.entries()) {
      const next = lapsed.slice(n + 1, n + 2);
      if (next.length > 0) {
        await seedCredentialRequests([...base, gone, ...next]);
        writes += 1;
      }
      const dismissed = Date.now();
      lastWrite = dismissed;
      await dismissCredentialRequest(gone.record_id);
      writes += 1;
      const want = [...base, ...next].map((row) => row.record_id).sort();
      await untilFrame(
        reader.frames,
        "credential_requests",
        `the read after dismissing ${gone.record_id} reaches the view`,
        dismissed,
        DECISION_DELAY_MS,
        (body) => isDeepStrictEqual(recordIds(body).sort(), want)
      );
    }
    expect(writes, "the writes that moved the list").toBe(30);

    const deltas = deltasAfter(reader.frames.of("credential_requests"), snapshot);
    atLeastOne(deltas.length, "the deltas after the snapshot");
    expect(reader.errors, "errors the page threw applying the frames").toEqual([]);
    expect(reader.frames.faults, "deltas the page's applyDelta refused").toEqual([]);

    const lastSeq = Number(snapshot.frame.seq) + deltas.length;
    await byDeadline(
      "the view equals a fresh GET /api/v1/credential-requests",
      lastWrite,
      BROKER_DELAY_MS,
      async () => ({
        applied: (await reportedListViews(reader.page)).credential_requests?.seq,
        route: (await getCredentialPending())?.pending ?? null,
        view: credentialBody(reader.frames.body("credential_requests")),
      }),
      ({ applied, route, view }) =>
        applied === lastSeq &&
        view.total === (route?.length ?? 0) &&
        isDeepStrictEqual(view.pending, route)
    );

    await expect
      .poll(async () => (await reportedListViews(reader.page)).credential_requests)
      .toMatchObject({ projected: base.length, rows: base.length });
  } finally {
    await reader.context.close();
  }
});

// c-list-views, the inbox row: the snapshot is keyed by id (step 1); thirty writes in Dispatch -
// asks opened, edited, replied to and answered, issues retitled, prioritised, assigned, closed and
// reopened, a row snoozed - come as deltas, each the next seq, applied with no error (step 2);
// within 5 s of each round of ten the view equals a fresh GET /api/v1/inbox, rows in its order
// (step 3); and the page's Inbox read holds one row for each of the route's (step 4).
// SLOW(>=2s): thirty writes in three rounds, each waited for until the view follows it.
test("contract: inbox", async ({ browser }) => {
  test.setTimeout(120_000);
  await seedContractSources();
  await createProject({ key: "CORE", name: "Core" });
  const words = [
    "Anchor",
    "Bridge",
    "Cedar",
    "Dune",
    "Ember",
    "Fjord",
    "Glass",
    "Harbor",
    "Island",
    "Jetty",
  ];
  const issues: Issue[] = [];
  for (const word of words) issues.push(await issue("CORE", `${word} work`));
  const asks: Ask[] = [];
  for (const [n, opened] of issues.slice(0, 6).entries()) {
    asks.push(
      await createAsk(
        opened.key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship the ${words[n]} work?` },
        asker
      )
    );
  }
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "inbox", loaded);
    if (snapshot.frame.type !== "snapshot") throw new Error("no snapshot");
    expect(snapshot.frame.seq).toBe("1");
    atLeastOne(inboxBody(snapshot.frame.body).asks.length, "the contract's Inbox snapshot rows");
    expect(inboxBody(snapshot.frame.body).total).toBe(asks.length);
    expect(Object.keys(snapshot.frame.revs.items.asks ?? {}).sort()).toEqual(
      asks.map((ask) => ask.id).sort()
    );
    for (const revision of Object.values(snapshot.frame.revs.items.asks ?? {})) {
      expect(revision, "a revision for each ask id").toMatch(/^[0-9a-f]{16}$/);
    }

    const key = (n: number) => nth(issues, n).key;
    const askId = (n: number) => nth(asks, n).id;
    const later = () => new Date(Date.now() + 3_600_000).toISOString();
    const rounds: (() => Promise<unknown>)[][] = [
      [
        ...[6, 7, 8, 9].map(
          (n) => () =>
            createAsk(
              key(n),
              { options: [{ label: "Go" }], question: `Go with ${words[n]}?` },
              asker
            )
        ),
        ...[0, 1, 2, 3, 4, 5].map(
          (n) => () => patchIssue(key(n), { title: `${words[n]} work, renamed` })
        ),
      ],
      [
        ...[0, 1, 2, 3].map(
          (n) => () => editAsk(askId(n), { question: `Ship the ${words[n]} work today?` }, asker)
        ),
        ...[0, 1, 2].map(
          (n) => () =>
            createComment(key(n), { ask_id: askId(n), body: `A word on ${words[n]}.` }, asker)
        ),
        ...[3, 4, 5].map((n) => () => patchIssue(key(n), { priority: n - 3 })),
      ],
      [
        ...[4, 5].map(
          (n) => () => answerAsk(askId(n), { expected_edited_at: null, selected: ["Ship"] })
        ),
        () => patchIssue(key(6), { status: "done" }),
        () => patchIssue(key(7), { status: "done" }),
        () => patchIssue(key(7), { status: "todo" }),
        ...[0, 1].map((n) => () => patchIssue(key(n), { assignee: "bob" })),
        ...[2, 3].map((n) => () => snoozeAsk(askId(n), later())),
        () => patchIssue(key(8), { title: "Island work, renamed" }),
      ],
    ];
    let writes = 0;
    for (const [n, round] of rounds.entries()) {
      let wrote = 0;
      for (const write of round) {
        wrote = Date.now();
        await write();
        writes += 1;
      }
      await untilViewIsRoute(
        reader,
        `round ${n + 1} of the writes reaches the view, which then equals the route`,
        wrote,
        () => inboxRoute()
      );
    }
    expect(writes, "the writes that moved the list").toBe(30);

    const deltas = deltasAfter(reader.frames.of("inbox"), snapshot);
    atLeastOne(deltas.length, "the deltas after the snapshot");
    expect(reader.errors, "errors the page threw applying the frames").toEqual([]);
    expect(reader.frames.faults, "deltas the page's applyDelta refused").toEqual([]);

    const route = await inboxRoute();
    atLeastOne(route.length, "the rows of the route's answer");
    await expect
      .poll(async () => (await reportedListViews(reader.page)).inbox)
      .toMatchObject({ projected: route.length, rows: route.length });
  } finally {
    await reader.context.close();
  }
});

// c-list-views, the bound row: 501 open asks give the first 500 rows and total 501, with no setting
// moved. Thirty retitles then exercise the same delta, fresh-read and projection contract at the bound.
// SLOW(>=2s): 501 asks seeded, then thirty writes and three view reads over the bounded list.
test("contract: inbox bound", async ({ browser }) => {
  test.setTimeout(180_000);
  await seedContractSources();
  await createProject({ key: "CORE", name: "Core" });
  const chains = 20;
  const issues = await Promise.all(
    Array.from({ length: chains }, (_, n) => issue("CORE", `Bound chain ${n + 1}`))
  );
  await Promise.all(
    issues.map(async (chain, n) => {
      for (let ask = 0; ask < (n === 0 ? 26 : 25); ask += 1) {
        await createAsk(chain.key, { question: `Bound ask ${n + 1}.${ask + 1}?` }, asker);
      }
    })
  );
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "inbox", loaded);
    if (snapshot.frame.type !== "snapshot") throw new Error("no snapshot");
    const body = inboxBody(snapshot.frame.body);
    atLeastOne(body.asks.length, "the bounded Inbox snapshot rows");
    expect(snapshot.frame.seq).toBe("1");
    expect(body.asks).toHaveLength(500);
    expect(body.total).toBe(501);
    expect(Object.keys(snapshot.frame.revs.items.asks ?? {})).toHaveLength(500);
    expect(Object.keys(snapshot.frame.revs.items.asks ?? {}).sort()).toEqual(
      body.asks.map((row) => row.id).sort()
    );
    for (const revision of Object.values(snapshot.frame.revs.items.asks ?? {})) {
      expect(revision).toMatch(/^[0-9a-f]{16}$/);
    }
    const initialRoute = await inboxRoute();
    expect(initialRoute).toHaveLength(501);
    expect(body.asks).toEqual(initialRoute.slice(0, 500));
    // The Inbox page shows the count its view leaves out: the 501st ask, past the bound.
    const omitted = reader.page.getByTestId("inbox-omitted");
    const omittedText = "The Inbox lists its first 500 asks. 1 more is not listed.";
    await expect(omitted).toHaveCount(1);
    await expect(omitted).toHaveText(omittedText);
    let writes = 0;
    for (let round = 0; round < 3; round += 1) {
      let wrote = 0;
      for (let n = 0; n < 10; n += 1) {
        const revision = round * 10 + n;
        const chain = nth(issues, revision % issues.length);
        wrote = Date.now();
        await patchIssue(chain.key, { title: `Bound chain, revision ${revision + 1}` });
        writes += 1;
      }
      await untilViewIsRoute(
        reader,
        "the bounded list equals the route after each round",
        wrote,
        () => inboxRoute(),
        (held, route) =>
          held.total === route.length && isDeepStrictEqual(held.asks, route.slice(0, 500))
      );
    }
    expect(writes).toBe(30);
    atLeastOne(
      deltasAfter(reader.frames.of("inbox"), snapshot).length,
      "the bounded list's deltas"
    );
    expect(reader.frames.faults).toEqual([]);
    expect(reader.errors).toEqual([]);
    await expect
      .poll(async () => (await reportedListViews(reader.page)).inbox)
      .toMatchObject({ rows: 500, projected: 500 });
    // The retitles move no ask past the bound: the count left out stays one.
    await expect(omitted).toHaveText(omittedText);
  } finally {
    await reader.context.close();
  }
});

// ---------------------------------------------------------------------------------------------
// c-credential-source
// ---------------------------------------------------------------------------------------------

// Step 1: a request seeded on the broker reaches the view within 20 s.
// SLOW(>=2s): the broker reader reads every 15 s, so the arrival waits for its next read.
test("credentials: arrival", async ({ browser }) => {
  test.setTimeout(90_000);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "credential_requests", loaded);
    expect(recordIds(snapshot.body)).toEqual([]);
    const arrival = credentialRequest("arriving", 1);
    const seeded = Date.now();
    await seedCredentialRequests([arrival]);
    await untilFrame(
      reader.frames,
      "credential_requests",
      "the request seeded on the broker reaches the view",
      seeded,
      BROKER_DELAY_MS,
      (body) => recordIds(body).includes(arrival.record_id)
    );
  } finally {
    await reader.context.close();
  }
});

// Step 2: right after a periodic broker read, the reader dismisses an expired request through
// Dispatch; it leaves the view within 3 s, and the count of broker reads rises by 1 within 1 s of
// the dismissal's answer.
// SLOW(>=2s): waits for the broker reader's next periodic read, up to 15 s, before it dismisses.
test("credentials: dismissal through Dispatch", async ({ browser }) => {
  test.setTimeout(90_000);
  const waiting = credentialRequest("waiting", 1);
  const lapsed = credentialRequest("lapsed", 60, "expired");
  await seedCredentialRequests([waiting, lapsed]);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "credential_requests", loaded);
    expect(recordIds(snapshot.body)).toEqual([waiting.record_id, lapsed.record_id]);
    const brokerReads = async () =>
      (await listMetrics()).counted(LIST_COUNTERS.readerReads, {
        kind: "credential_requests",
        reader: personReader("alice"),
        source: "broker",
      });
    const before = await brokerReads();
    const watching = Date.now();
    const periodic = await byDeadline(
      "a periodic broker read",
      watching,
      BROKER_DELAY_MS,
      brokerReads,
      (count) => count > before,
      100
    );

    const dismissed = Date.now();
    await dismissCredentialRequest(lapsed.record_id);
    const answered = Date.now();
    const [, after] = await Promise.all([
      untilFrame(
        reader.frames,
        "credential_requests",
        "the dismissed request leaves the view",
        dismissed,
        DECISION_DELAY_MS,
        (body) => !recordIds(body).includes(lapsed.record_id)
      ),
      byDeadline(
        "the broker read after the dismissal",
        answered,
        1_000,
        brokerReads,
        (count) => count > periodic
      ),
    ]);
    expect(after, "broker reads after the dismissal").toBe(periodic + 1);
  } finally {
    await reader.context.close();
  }
});

// Step 3: the broker lists a request no more, as a decision on its own page leaves the list; the
// row leaves the view within 20 s.
// SLOW(>=2s): the broker reader reads every 15 s, so the change waits for its next read.
test("credentials: decision on the broker", async ({ browser }) => {
  test.setTimeout(90_000);
  const kept = credentialRequest("kept", 1);
  const decided = credentialRequest("decided", 2);
  await seedCredentialRequests([kept, decided]);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "credential_requests", loaded);
    expect(recordIds(snapshot.body)).toEqual([kept.record_id, decided.record_id]);
    const reseeded = Date.now();
    await seedCredentialRequests([kept]);
    await untilFrame(
      reader.frames,
      "credential_requests",
      "the request the broker no longer lists leaves the view",
      reseeded,
      BROKER_DELAY_MS,
      (body) => isDeepStrictEqual(recordIds(body), [kept.record_id])
    );
  } finally {
    await reader.context.close();
  }
});

// Step 4: the broker lists one request as expired once its deadline passes; the view shows that
// state within 20 s.
// SLOW(>=2s): the broker reader reads every 15 s, so the change waits for its next read.
test("credentials: expiry", async ({ browser }) => {
  test.setTimeout(90_000);
  const lapsing = credentialRequest("lapsing", 1);
  await seedCredentialRequests([lapsing]);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "credential_requests", loaded);
    expect(credentialBody(snapshot.body).pending?.[0]?.state).toBe("pending");
    const reseeded = Date.now();
    await seedCredentialRequests([
      {
        ...lapsing,
        state: "expired",
        expires_at: brokerMoment(Date.now() - 1_000),
      },
    ]);
    await untilFrame(
      reader.frames,
      "credential_requests",
      "the request's expired state reaches the view",
      reseeded,
      BROKER_DELAY_MS,
      (body) =>
        credentialBody(body).pending?.find((row) => row.record_id === lapsing.record_id)?.state ===
        "expired"
    );
  } finally {
    await reader.context.close();
  }
});

// Step 5: three tabs of one reader for 60 s; the count of broker reads for that reader rises by at
// most 5, and by at least one.
// SLOW(>=2s): the check holds three tabs open for 60 s.
test("credentials: one broker read", async ({ browser }) => {
  test.setTimeout(150_000);
  await seedCredentialRequests([credentialRequest("standing", 1)]);
  const context = await asUser(browser, "alice");
  try {
    const tabs = [];
    for (let n = 0; n < 3; n += 1) {
      const loaded = Date.now();
      const tab = await openTab(context);
      await snapshotOf(tab.frames, "credential_requests", loaded);
      tabs.push(tab);
    }
    const brokerReads = async () =>
      (await listMetrics()).counted(LIST_COUNTERS.readerReads, {
        kind: "credential_requests",
        reader: personReader("alice"),
        source: "broker",
      });
    const before = await brokerReads();
    await quietFor(
      "three tabs of one reader read the broker at most 5 times in 60 s",
      60_000,
      brokerReads,
      (count) => count - before <= 5
    );
    const rose = (await brokerReads()) - before;
    atLeastOne(rose, "the broker reads of three tabs in 60 s");
    expect(rose).toBeLessThanOrEqual(5);
    for (const tab of tabs) {
      expect(
        (await reportedListViews(tab.page)).credential_requests,
        "each tab still holds its view"
      ).toBeDefined();
    }
  } finally {
    await context.close();
  }
});

// The rows stay when the broker fails to answer, and the view says the broker is unavailable (gap
// analysis finding 17): the fake broker answers `GET /v1/pending` 503.
// SLOW(>=2s): the failed read is the broker reader's next periodic one, up to 15 s away.
test("credentials: broker failure", async ({ browser }) => {
  test.setTimeout(90_000);
  const first = credentialRequest("first", 1);
  const second = credentialRequest("second", 2);
  await seedCredentialRequests([first, second]);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "credential_requests", loaded);
    expect(credentialBody(snapshot.body).broker).toBe("answered");
    const requests = reader.page.getByRole("region", { name: "Credential requests" });
    await expect(requests.getByRole("listitem")).toHaveCount(2);
    const failed = Date.now();
    await failPendingReads(503);
    const unavailable = await untilFrame(
      reader.frames,
      "credential_requests",
      "the view says the broker is unavailable",
      failed,
      BROKER_DELAY_MS,
      (body) => credentialBody(body).broker === "unavailable"
    );
    expect(recordIds(unavailable.body), "the rows the view keeps").toEqual([
      first.record_id,
      second.record_id,
    ]);
    await expect(requests.getByRole("listitem")).toHaveCount(2);
  } finally {
    await reader.context.close();
  }
});

// ---------------------------------------------------------------------------------------------
// c-inbox-source
// ---------------------------------------------------------------------------------------------

// Step 1: an ask on an issue with no assignee, then eleven writes in turn, each waited for: each
// reaches the reader's view within 5 s, and the view then equals a fresh GET /api/v1/inbox; the
// close and the answer take the row out, and the reopen brings it back.
// SLOW(>=2s): eleven writes at the check's 3 s cadence, each observed in the view.
test("inbox: each moving write", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const parent = await issue("CORE", "Parent plan", { priority: 3 });
  const child = await issue("CORE", "Child work", { parent: parent.key });
  await patchIssue(child.key, { assignee: null });
  const ask = await createAsk(
    child.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the child work?" },
    asker
  );
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "inbox", loaded);
    expect(askIds(snapshot.body)).toEqual([ask.id]);
    expect(askRow(snapshot.body, ask.id)?.issue?.assignee ?? null).toBeNull();
    const writes: [string, () => Promise<unknown>, "row" | "gone"][] = [
      [
        "move the project's default assignee",
        () => putProjectDefaultAssignee("CORE", { assignee: "bob" }),
        "row",
      ],
      [
        "reply on the ask",
        () => createComment(child.key, { ask_id: ask.id, body: "A reply." }, asker),
        "row",
      ],
      [
        "edit its question",
        () => editAsk(ask.id, { question: "Ship the child work today?" }, asker),
        "row",
      ],
      ["retitle its issue", () => patchIssue(child.key, { title: "Child work, renamed" }), "row"],
      ["assign the issue", () => patchIssue(child.key, { assignee: "alice" }), "row"],
      ["move the priority of its parent", () => patchIssue(parent.key, { priority: 1 }), "row"],
      ["claim it", () => claimIssue(child.key, asker), "row"],
      [
        "snooze the ask's row",
        () => snoozeAsk(ask.id, new Date(Date.now() + 3_600_000).toISOString()),
        "row",
      ],
      ["close the issue", () => patchIssue(child.key, { status: "done" }), "gone"],
      ["reopen it", () => patchIssue(child.key, { status: "todo" }), "row"],
      [
        "answer the ask",
        async () =>
          answerAsk(ask.id, {
            expected_edited_at: (await getAsk(ask.id)).ask.edited_at,
            selected: ["Ship"],
          }),
        "gone",
      ],
    ];
    let nextWriteAt = Date.now();
    for (const [name, write, after] of writes) {
      // Schedule the check's 3 s cadence; the frame, not elapsed time, proves each change.
      await delay(Math.max(0, nextWriteAt - Date.now()));
      const wrote = Date.now();
      nextWriteAt = wrote + 3_000;
      await write();
      const reached = await untilViewIsRoute(reader, `${name}: reaches the view`, wrote, () =>
        inboxRoute()
      );
      expect(askIds(reached.body).includes(ask.id), `${name}: the ask's row`).toBe(after === "row");
    }
  } finally {
    await reader.context.close();
  }
});

/** A write parked at the hold `name`, and how to let it commit. */
interface ParkedWrite<T> {
  /** Releases the hold, so the write commits, and answers the write's answer. */
  release(): Promise<T>;
}

/** Arms the hold `name` on writes of `type` naming `issue`, starts `write`, which parks there in
 *  its transaction after its event's append, and answers once it has parked. */
async function parked<T>(
  name: string,
  hold: { type: string; issue: string },
  write: () => Promise<T>
): Promise<ParkedWrite<T>> {
  await holdEventWrite(name, hold);
  const started = Date.now();
  const answer = write();
  // The row awaits the answer once it releases the hold; until then a failure is kept for it.
  answer.catch(() => undefined);
  await byDeadline(
    `the write parks at the hold ${name}`,
    started,
    LOAD_MS,
    () => eventHold(name),
    (state) => state.parked
  );
  return {
    release: async () => {
      await releaseEventWrite(name);
      return answer;
    },
  };
}

// Step 2: while the hold hook holds a write on another issue open, the row retitles the ask's
// issue: the new title reaches the view within 5 s, before the hold ends, and the count of marks
// taken ahead of the horizon rises.
// SLOW(>=2s): a parked transaction and a marked view read under the two-second floor.
test("inbox: horizon held", async ({ browser }) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const shown = await issue("CORE", "Shipping work");
  const other = await issue("CORE", "Other errand");
  const ask = await createAsk(shown.key, { question: "Ship the shipping work?" }, asker);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    await snapshotOf(reader.frames, "inbox", loaded);
    await inboxCaughtUp(reader, shown.key);
    const held = await parked("other", { issue: other.key, type: "issue.updated" }, () =>
      patchIssue(other.key, { title: "Other errand, renamed" })
    );
    const ahead = (await listMetrics()).count(LIST_COUNTERS.marksAhead);
    const retitled = Date.now();
    await patchIssue(shown.key, { title: "Shipping work, renamed" });
    await untilFrame(
      reader.frames,
      "inbox",
      "the retitle reaches the view while the other write stays open",
      retitled,
      INBOX_DELAY_MS,
      (body) => askRow(body, ask.id)?.issue?.title === "Shipping work, renamed"
    );
    expect((await eventHold("other")).parked, "the other write is still held").toBe(true);
    atLeastOne(
      (await listMetrics()).count(LIST_COUNTERS.marksAhead) - ahead,
      "marks taken ahead of the horizon"
    );
    await held.release();
  } finally {
    await reader.context.close();
  }
});

// Step 3: the row opens an ask while the hold hook holds that write open, and a write of another
// issue commits meanwhile; the held ask reaches the view within 5 s of its release.
// SLOW(>=2s): the other issue's write and the release are each read no sooner than 2 s apart.
test("inbox: held write", async ({ browser }) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const asked = await issue("CORE", "Asked work");
  const other = await issue("CORE", "Other errand");
  const otherAsk = await createAsk(other.key, { question: "Run the other errand?" }, asker);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    await snapshotOf(reader.frames, "inbox", loaded);
    const held = await parked("asked", { issue: asked.key, type: "ask.opened" }, () =>
      createAsk(asked.key, { question: "Ship the asked work?" }, asker)
    );
    const meanwhile = Date.now();
    await patchIssue(other.key, { title: "Other errand, renamed" });
    await untilFrame(
      reader.frames,
      "inbox",
      "the other issue's write reaches the view while the ask is held",
      meanwhile,
      INBOX_DELAY_MS,
      (body) => askRow(body, otherAsk.id)?.issue?.title === "Other errand, renamed"
    );
    const released = Date.now();
    const ask = await held.release();
    await untilFrame(
      reader.frames,
      "inbox",
      "the held ask reaches the view after its release",
      released,
      INBOX_DELAY_MS,
      (body) => askIds(body).includes(ask.id)
    );
  } finally {
    await reader.context.close();
  }
});

// Step 4: with the limit of open gaps at 1, two held asks in project A stand as two gaps and the
// older is dropped; three moving writes in A, 3 s apart, each reach R's view within 5 s while
// both holds stay. Release the retained gap first, then the dropped gap, 3 s apart: each ask reaches
// the view within 5 s of release (at or before the horizon passes it). Gaps dropped rises by 1,
// R's reads by exactly 5, and U, who sees only C, reads nothing until 10 s after the last release.
// SLOW(>=2s): five reads at least 2 s apart, then the check's 10 s watch of U's reads.
test("inbox: gap fallback", async ({ browser }) => {
  test.setTimeout(120_000);
  await setListSettings({ open_gap_limit: 1 });
  const r = { login: "rhea@example.com" };
  await createProject({ key: "AAA", name: "Project A" });
  await createProject({ key: "CCC", name: "Project C" }, { login: "bob" });
  const firstHeld = await issue("AAA", "First held work");
  const secondHeld = await issue("AAA", "Second held work");
  const moving = await issue("AAA", "Moving work");
  const movingAsk = await createAsk(moving.key, { question: "Ship the moving work?" }, asker);
  const control = await issue("CCC", "Public control");
  const controlAsk = await createAsk(control.key, { question: "Public control?" }, asker);
  await accessHook({ kind: "person", op: "add", principal: r.login, project: "AAA" });
  const holders = [{ login: "gap-one@example.com" }, { login: "gap-two@example.com" }];
  for (const holder of holders) {
    await accessHook(
      { kind: "person", op: "add", principal: holder.login, project: "AAA" },
      holder
    );
  }
  await accessHook({ op: "visibility", project: "AAA", visibility: "private" });

  const loaded = Date.now();
  const reader = await openReader(browser, r.login);
  const unseeing = await openReader(browser, "bob");
  try {
    expect(askIds((await snapshotOf(reader.frames, "inbox", loaded)).body).sort()).toEqual(
      [movingAsk.id, controlAsk.id].sort()
    );
    expect(askIds((await snapshotOf(unseeing.frames, "inbox", loaded)).body)).toEqual([
      controlAsk.id,
    ]);
    await inboxBaseline([reader.frames, unseeing.frames], control.key);
    const before = await listMetrics();
    const rReads = before.counted(LIST_COUNTERS.readerReads, {
      kind: "inbox",
      reader: personReader(r.login),
      source: "database",
    });
    const uReads = before.counted(LIST_COUNTERS.readerReads, {
      kind: "inbox",
      reader: personReader("bob"),
      source: "database",
    });
    const dropped = before.count(LIST_COUNTERS.gapsDropped);
    const uQuiet = async () =>
      (await listMetrics()).count(LIST_COUNTERS.readerReads, {
        kind: "inbox",
        reader: personReader("bob"),
        source: "database",
      }) === uReads;

    const first = await parked("first", { issue: firstHeld.key, type: "ask.opened" }, () =>
      createAsk(firstHeld.key, { question: "Ship the first held work?" }, nth(holders, 0))
    );
    const second = await parked("second", { issue: secondHeld.key, type: "ask.opened" }, () =>
      createAsk(secondHeld.key, { question: "Ship the second held work?" }, nth(holders, 1))
    );
    const movingWrites: [string, () => Promise<unknown>, (row: InboxRow | undefined) => boolean][] =
      [
        [
          "retitle",
          () => patchIssue(moving.key, { title: "Moving work, renamed" }, r),
          (row) => row?.issue?.title === "Moving work, renamed",
        ],
        [
          "priority",
          () => patchIssue(moving.key, { priority: 2 }, r),
          (row) => row?.resolved_priority === 2,
        ],
        [
          "reply",
          () => createComment(moving.key, { ask_id: movingAsk.id, body: "On its way." }, r),
          (row) => (row?.thread.replies?.length ?? 0) > 0,
        ],
      ];
    let nextMovingAt = Date.now();
    for (const [name, write, shows] of movingWrites) {
      // Wait out what is left of the check's 3 s between moving writes, counted from the last
      // write's start; the frame, not elapsed time, proves each write reached R's view.
      await delay(Math.max(0, nextMovingAt - Date.now()));
      const wrote = Date.now();
      nextMovingAt = wrote + 3_000;
      await write();
      await untilFrame(
        reader.frames,
        "inbox",
        `the ${name} reaches R's view while both holds stay`,
        wrote,
        INBOX_DELAY_MS,
        (body) => shows(askRow(body, movingAsk.id))
      );
    }
    expect((await eventHold("first")).parked && (await eventHold("second")).parked).toBe(true);

    // Release the retained gap first: its commit is read ahead while the older gap still holds
    // the horizon. Releasing the dropped gap next lets the ordered feed mark it.
    let nextReleaseAt = Date.now();
    for (const [name, held] of [
      ["second", second],
      ["first", first],
    ] as const) {
      // Wait out what is left of the check's 3 s between the two releases, counted from the last
      // release's start; the frame, not elapsed time, proves each ask reached R's view.
      await delay(Math.max(0, nextReleaseAt - Date.now()));
      const released = Date.now();
      nextReleaseAt = released + 3_000;
      const ask = await held.release();
      await untilFrame(
        reader.frames,
        "inbox",
        `the ${name} held ask reaches R's view after the horizon passes it`,
        released,
        INBOX_DELAY_MS,
        (body) => askIds(body).includes(ask.id)
      );
    }
    expect(await uQuiet(), "U's reads since the first hold").toBe(true);
    // The check watches U for 10 s after the last release.
    await quietFor(
      "U reads nothing for 10 s after the last release",
      10_000,
      uQuiet,
      (quiet) => quiet
    );

    const after = await listMetrics();
    expect(atLeastOne(after.count(LIST_COUNTERS.gapsDropped) - dropped, "gaps dropped")).toBe(1);
    expect(
      after.count(LIST_COUNTERS.readerReads, {
        kind: "inbox",
        reader: personReader(r.login),
        source: "database",
      }) - rReads,
      "R's reads: one for each moving write and each released ask"
    ).toBe(5);
  } finally {
    await unseeing.context.close();
    await reader.context.close();
  }
});

// Step 5: with the Inbox bound at 5, seven asks each on an issue of its own under a parent of its
// own; a raise of the 7th's parent's priority brings it into the first page within 5 s: the view
// equals the route's first 5 rows in order, the row it pushed out leaves, and the total stays 7.
// SLOW(>=2s): fourteen issues and seven asks seeded, then a priority move under the read floor.
test("inbox: promotion", async ({ browser }) => {
  test.setTimeout(90_000);
  await setListSettings({ inbox_bound: 5 });
  await createProject({ key: "CORE", name: "Core" });
  const words = ["Anchor", "Bridge", "Cedar", "Dune", "Ember", "Fjord", "Glass"];
  const asks: Ask[] = [];
  const parents = [];
  const children: Issue[] = [];
  for (const word of words) {
    const parent = await issue("CORE", `${word} plan`);
    const child = await issue("CORE", `${word} task`, { parent: parent.key });
    children.push(child);
    parents.push(parent);
    asks.push(await createAsk(child.key, { question: `Ship the ${word} task?` }, asker));
  }
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    const snapshot = await snapshotOf(reader.frames, "inbox", loaded);
    const newestFirst = asks.map((ask) => ask.id).reverse();
    expect(askIds(snapshot.body)).toEqual(newestFirst.slice(0, 5));
    expect(inboxBody(snapshot.body).total).toBe(7);
    await inboxCaughtUp(reader, nth(children, 6).key);
    // The 7th row is the oldest ask, under the first parent; it pushes the 5th row out.
    const promoted = newestFirst[6];
    const pushed = newestFirst[4];
    const raised = Date.now();
    await patchIssue(nth(parents, 0).key, { priority: 1 });
    const reached = await untilViewIsRoute(
      reader,
      "the promoted ask reaches the first page",
      raised,
      () => inboxRoute(),
      (body, route) => isDeepStrictEqual(body.asks, route.slice(0, 5))
    );
    expect(askIds(reached.body)[0]).toBe(promoted);
    expect(askIds(reached.body), "the row it pushed out").not.toContain(pushed);
    expect(inboxBody(reached.body).total).toBe(7);
  } finally {
    await reader.context.close();
  }
});

// Step 6: a second reader snoozes a row both see: the inbox kind's count of database reads moves
// by exactly 1, the read of the snoozer's own view.
// SLOW(>=2s): watches for a read of the first reader's view for the window a mark would take.
test("inbox: other reader's snooze", async ({ browser }) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const shared = await issue("CORE", "Shared work");
  const ask = await createAsk(shared.key, { question: "Ship the shared work?" }, asker);
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  const snoozer = await openReader(browser, "bob");
  try {
    await snapshotOf(reader.frames, "inbox", loaded);
    await snapshotOf(snoozer.frames, "inbox", loaded);
    await inboxBaseline([reader.frames, snoozer.frames], shared.key);
    const kindReads = async () =>
      (await listMetrics()).counted(LIST_COUNTERS.reads, { kind: "inbox", source: "database" });
    const before = await kindReads();
    const readerFrames = reader.frames.of("inbox").length;
    const snoozed = Date.now();
    await snoozeAsk(ask.id, new Date(Date.now() + 3_600_000).toISOString(), { login: "bob" });
    await untilFrame(
      snoozer.frames,
      "inbox",
      "the snooze reaches the snoozer's view",
      snoozed,
      INBOX_DELAY_MS,
      (body) => typeof askRow(body, ask.id)?.snoozed_until === "string"
    );
    await quietFor(
      "no read of the other reader's view follows the snooze",
      NO_READ_WINDOW_MS,
      async () => ({ frames: reader.frames.of("inbox").length, reads: await kindReads() }),
      ({ frames, reads }) => frames === readerFrames && reads <= before + 1
    );
    expect((await kindReads()) - before, "the inbox kind's database reads").toBe(1);
  } finally {
    await snoozer.context.close();
    await reader.context.close();
  }
});

// Step 7: an ask opens in a private project the reader does not see: the reader's count of
// database reads moves by 0, and no frame comes.
// SLOW(>=2s): watches for a read for the window a mark would take.
test("inbox: unseen project", async ({ browser }) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const seen = await issue("CORE", "Seen work");
  await createAsk(seen.key, { question: "Ship the seen work?" }, asker);
  await createProject({ key: "PRIV", name: "Private" }, { login: "bob@example.com" });
  const hidden = await createIssue(
    { force: true, project: "PRIV", title: "Hidden work" },
    { login: "bob@example.com" }
  );
  await accessHook(
    { kind: "person", op: "add", principal: "bob@example.com", project: "PRIV" },
    { login: "bob@example.com" }
  );
  await accessHook(
    { op: "visibility", project: "PRIV", visibility: "private" },
    { login: "bob@example.com" }
  );
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    await snapshotOf(reader.frames, "inbox", loaded);
    await inboxBaseline([reader.frames], seen.key);
    const reads = () => readerReads("inbox", "database");
    const before = (await listMetrics()).counted(LIST_COUNTERS.readerReads, {
      kind: "inbox",
      reader: personReader("alice"),
      source: "database",
    });
    const framesBefore = reader.frames.of("inbox").length;
    const opened = await createAsk(
      hidden.key,
      { question: "Ship the hidden work?" },
      { login: "bob@example.com" }
    );
    expect(
      (await inboxRoute("bob@example.com")).map((row) => row.id),
      "bob's Inbox"
    ).toContain(opened.id);
    await quietFor(
      "the ask in the private project reads nothing for the reader",
      NO_READ_WINDOW_MS,
      async () => ({ frames: reader.frames.of("inbox").length, reads: await reads() }),
      (seenNow) => seenNow.frames === framesBefore && seenNow.reads === before
    );
  } finally {
    await reader.context.close();
  }
});

// Step 8: fifty writes that can move no row - comments on an issue with no open ask, messages
// between sessions and a document version with no ask - move the view's count of database reads
// by 0 and send no frame.
// SLOW(>=2s): fifty writes, then the window a mark of the last one would take.
test("inbox: writes that move no row", async ({ browser }) => {
  test.setTimeout(90_000);
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const shown = await issue("CORE", "Shown work");
  await createAsk(shown.key, { question: "Ship the shown work?" }, asker);
  const quiet = await issue("CORE", "Quiet errand");
  const document = await createProjectDocument("CORE", {
    content: "# Notes\n\nA passage with no question.\n",
    name: "Notes",
  });
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    await snapshotOf(reader.frames, "inbox", loaded);
    await inboxBaseline([reader.frames], shown.key);
    const reads = () => readerReads("inbox", "database");
    const before = (await listMetrics()).counted(LIST_COUNTERS.readerReads, {
      kind: "inbox",
      reader: personReader("alice"),
      source: "database",
    });
    const framesBefore = reader.frames.of("inbox").length;
    const unmoved = async () => ({
      frames: reader.frames.of("inbox").length,
      reads: await reads(),
    });
    const still = (seenNow: { frames: number; reads: number }) =>
      seenNow.frames === framesBefore && seenNow.reads === before;
    const other = {
      actor: { id: OTHER_SESSION.session_id, kind: "session" as const },
      as: "agent" as const,
    };
    let writes = 0;
    for (let n = 0; n < 30; n += 1) {
      await createComment(
        quiet.key,
        { body: `Comment ${n + 1} on a quiet errand.` },
        n % 2 === 0 ? asker : other
      );
      writes += 1;
    }
    for (let n = 0; n < 19; n += 1) {
      const [from, to] = n % 2 === 0 ? [asker, OTHER_SESSION] : [other, THREAD_SESSION];
      await createMessage(
        quiet.key,
        { body: `Message ${n + 1}.`, delivery: "btw", target: `session:${to.session_id}` },
        from
      );
      writes += 1;
    }
    await editArtifact(
      document.artifact.id,
      { ops: [{ after: "end", markdown: "Another passage.\n", op: "insert" }] },
      { as: "agent" }
    );
    writes += 1;
    expect(writes).toBe(50);
    expect(still(await unmoved()), "reads or frames during the writes").toBe(true);
    await quietFor("the writes read nothing and send no frame", NO_READ_WINDOW_MS, unmoved, still);
  } finally {
    await reader.context.close();
  }
});

// Step 9: 100 moving writes, one each 300 ms over 30 s, move the reader's count of database reads
// by at most 16, and by at least one.
// SLOW(>=2s): the check's 30 s of writes.
test("inbox: read rate", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const words = ["Anchor", "Bridge", "Cedar", "Dune"];
  const issues: Issue[] = [];
  for (const word of words) {
    const moved = await issue("CORE", `${word} work`);
    await createAsk(moved.key, { question: `Ship the ${word} work?` }, asker);
    issues.push(moved);
  }
  const loaded = Date.now();
  const reader = await openReader(browser, "alice");
  try {
    await snapshotOf(reader.frames, "inbox", loaded);
    const before = (await listMetrics()).counted(LIST_COUNTERS.readerReads, {
      kind: "inbox",
      reader: personReader("alice"),
      source: "database",
    });
    // One write each 300 ms on the check's own cadence, each sent when its turn comes and never
    // waiting for the one before, spread over four issues so no write waits on another's lock.
    const start = Date.now();
    const writes: Promise<unknown>[] = [];
    let lastWrite = 0;
    for (let n = 0; n < 100; n += 1) {
      const turn = start + n * 300 - Date.now();
      // Wait out the rest of this write's 300 ms turn, counted from the start, so the hundred
      // writes keep the check's cadence of one each 300 ms over 30 s.
      if (turn > 0) await delay(turn);
      const moved = nth(issues, n % issues.length);
      lastWrite = Date.now();
      writes.push(
        patchIssue(moved.key, { title: `${words[n % words.length]} work, take ${n + 1}` })
      );
    }
    await Promise.all(writes);
    await untilViewIsRoute(reader, "the last write reaches the view", lastWrite, () =>
      inboxRoute()
    );
    const rose =
      (await listMetrics()).count(LIST_COUNTERS.readerReads, {
        kind: "inbox",
        reader: personReader("alice"),
        source: "database",
      }) - before;
    atLeastOne(rose, "the reader's database reads over the writes");
    expect(rose).toBeLessThanOrEqual(16);
  } finally {
    await reader.context.close();
  }
});

// ---------------------------------------------------------------------------------------------
// c-list-views and c-roster-source: agents
// ---------------------------------------------------------------------------------------------

const ROSTER_DELAY_MS = 10_000;

/** The fixture pins heartbeats, so a quiet seen view really stays quiet between the driven changes. */
function rosterSessions(count = 20): FakeSession[] {
  const seen = Date.now();
  return Array.from({ length: count }, (_, n) => ({
    session_id: `list-session-${String(n).padStart(2, "0")}`,
    title: `List session ${n}`,
    roles: n === 5 ? ["planner"] : [],
    capabilities: ["btw"],
    last_seen: seen,
  }));
}

/** Expanded session references draw exactly the scoped set, without a full-list reader. */
async function scopedIssue(sessions: readonly FakeSession[], project = "ROSTER") {
  await createProject({ key: project, name: project });
  const host = await issue(project, "The scoped roster's sessions");
  const references = await createComment(host.key, {
    body: sessions.map((session) => `dispatch://agent/${session.session_id}`).join(" "),
  });
  if (sessions[0] !== undefined) {
    await claimIssue(host.key, {
      as: "agent",
      actor: { id: sessions[0].session_id, kind: "session" },
    });
  }
  return { ...host, references: references.id };
}

/** The final scoped set after the Conversation has drawn its references. */
async function scopedSnapshot(reader: ReaderTab, ids: readonly string[], role?: string) {
  const want = [...ids].sort();
  const taken = await byDeadline(
    "the page subscribes its drawn scoped set",
    Date.now(),
    LOAD_MS,
    () =>
      reader.frames.of("agents").find((frame) => {
        if (frame.view.kind !== "agents" || !("query" in frame.view)) return false;
        const query = new URLSearchParams(frame.view.query);
        return (
          isDeepStrictEqual(query.getAll("id").sort(), want) &&
          isDeepStrictEqual(query.getAll("role"), role === undefined ? [] : [role])
        );
      }),
    (frame) => frame?.frame.type === "snapshot" || frame?.frame.type === "delta"
  );
  if (taken === undefined || taken.view.kind !== "agents" || !("query" in taken.view)) {
    throw new Error("UNKNOWN: the page has no scoped agents frame");
  }
  return taken;
}

async function agentChange(
  reader: ReaderTab,
  from: number,
  what: string,
  accepts: (body: AgentsLiveBody) => boolean,
  within = ROSTER_DELAY_MS
) {
  return untilFrame(reader.frames, "agents", what, from, within, (body) =>
    accepts(agentsBody(body))
  );
}

/** The route's full rows as a seen body joins them, in the route's heartbeat/id order. */
function fullAgentRows(body: AgentsLiveBody) {
  return body.agents
    .map((row) => ({
      ...row,
      last_seen: body.last_seen[row.session_id] ?? 0,
      last_activity: body.last_activity[row.session_id] ?? null,
      open_asks: body.open_asks[row.session_id] ?? 0,
      ...(body.tmux_place[row.session_id] === undefined
        ? {}
        : { tmux_place: body.tmux_place[row.session_id] }),
    }))
    .sort((a, b) => b.last_seen - a.last_seen || a.session_id.localeCompare(b.session_id));
}

for (const mode of ["scoped", "all", "seen"] as const) {
  // c-list-views steps 1-4: the real chunk, all-states and full seen projections, respectively.
  // SLOW(>=2s): thirty listener writes in three observed batches, on the real roster refresher.
  test(`contract: agents ${mode}`, async ({ browser }) => {
    test.setTimeout(100_000);
    await seedContractSources();
    const sessions = rosterSessions();
    await setLiveSessions(sessions);
    const host = await scopedIssue(sessions.slice(0, 5));
    const roleComment = await createComment(host.key, {
      body: "Ask dispatch://role/planner to review.",
    });
    const allPage = mode === "all" ? await allAgentsPage(nth(sessions, 0).session_id) : "";
    const loaded = Date.now();
    const socketReady = Promise.withResolvers<void>();
    const reader = await openReader(
      browser,
      "alice",
      mode === "scoped" ? `/issues/${host.key}/conversation` : mode === "all" ? allPage : "/agents",
      mode === "scoped"
        ? (page) =>
            page.routeWebSocket(isLiveSocketUrl, async (route) => {
              await socketReady.promise;
              connect(route);
            })
        : undefined
    );
    try {
      if (mode === "scoped") {
        await expandedComment(reader.page, host.references);
        await expandedComment(reader.page, roleComment.id);
      }
      socketReady.resolve();
      const first =
        mode === "scoped"
          ? await scopedSnapshot(
              reader,
              sessions.slice(0, 5).map((s) => s.session_id),
              "planner"
            )
          : await snapshotOf(reader.frames, "agents", loaded);
      const body = agentsBody(first.body);
      expect(body.agents).toHaveLength(mode === "scoped" ? 6 : 20);
      expect(body.total).toBe(mode === "scoped" ? 6 : 20);
      expect(first.frame.type).toBe("snapshot");
      if (first.frame.type !== "snapshot") throw new Error("no contract snapshot");
      expect(first.frame.seq).toBe("1");
      expect(Object.keys(first.frame.revs.items.agents ?? {}).sort()).toEqual(
        body.agents.map((row) => row.session_id).sort()
      );
      for (const rev of Object.values(first.frame.revs.items.agents ?? {}))
        expect(rev).toMatch(/^[0-9a-f]{16}$/);
      let writes = 0;
      let lastWrite = 0;
      for (let batch = 0; batch < 3; batch += 1) {
        lastWrite = Date.now();
        for (let n = 0; n < 10; n += 1) {
          const at = n % 6;
          sessions[at] = { ...nth(sessions, at), title: `Contract batch ${batch} write ${n}` };
          await setLiveSessions(sessions);
          writes += 1;
        }
        await agentChange(
          reader,
          lastWrite,
          `listener batch ${batch} reaches the ${mode} view`,
          (answer) => answer.agents.some((row) => row.title === `Contract batch ${batch} write 9`)
        );
      }
      expect(writes).toBe(30);
      const scoped =
        first.view.kind === "agents" && "query" in first.view ? first.view.query : undefined;
      const reportKey =
        mode === "scoped" ? `agents ${scoped}` : `agents all${mode === "seen" ? " seen" : ""}`;
      await byDeadline(
        "the applied agents projection equals its fresh route",
        lastWrite,
        ROSTER_DELAY_MS,
        async () => {
          const answer = agentsBody(reader.frames.body("agents"));
          const full = await listAgents();
          const rows = await statesRoute(
            reader.page,
            scoped ??
              new URLSearchParams(sessions.map((session) => ["id", session.session_id])).toString()
          );
          const report = (await reportedListViews(reader.page))[reportKey];
          // The counts lead what a failure prints, which it cuts at 600 characters: the rows the
          // page holds and projects against the route's.
          return { report, routeRows: rows.length, answer, full, rows };
        },
        ({ answer, full, rows, report }) =>
          isDeepStrictEqual(answer.agents, rows) &&
          (mode !== "seen" || isDeepStrictEqual(fullAgentRows(answer), full)) &&
          (mode === "scoped" ||
            isDeepStrictEqual(
              answer.agents.map((r) => r.session_id).sort(),
              full.map((r) => r.session_id).sort()
            )) &&
          report?.rows === rows.length &&
          report.projected === rows.length
      );
      atLeastOne(
        deltasAfter(
          reader.frames.of("agents").filter((f) => f.frame.sub === first.frame.sub),
          first
        ).length,
        "agents deltas"
      );
      expect(reader.frames.faults).toEqual([]);
      expect(reader.errors).toEqual([]);
    } finally {
      await reader.context.close();
    }
  });
}

// SLOW(>=2s): a real token mint and authenticated socket refusals alongside the served agents view.
test("contract: scope", async ({ browser }) => {
  test.setTimeout(60_000);
  await setLiveSessions(rosterSessions());
  const context = await asUser(browser, "alice");
  try {
    const minted = await context.request.post("/api/v1/me/agent-tokens", {
      data: { name: "List reader without person", scopes: [] },
      headers: { Origin: dashboardOrigin },
    });
    expect(minted.status(), await minted.text()).toBe(201);
    const token: { token: string } = await minted.json();
    await context.clearCookies();
    await context.setExtraHTTPHeaders({ Authorization: `Bearer ${token.token}` });
    const page = await context.newPage();
    const frames = listFrames(page);
    // A real response keeps Chromium's local-network address space; a fulfilled HTML document
    // is treated as public and cannot open a loopback socket.
    await page.goto("/api/v1/whoami");
    const query = new URLSearchParams(
      Array.from({ length: 101 }, (_, n) => ["id", `scope-${n}`])
    ).toString();
    await page.evaluate(async (tooMany) => {
      const socket = new WebSocket(`${location.origin.replace(/^http/, "ws")}/ws/live`);
      const opened = Promise.withResolvers<void>();
      socket.addEventListener("open", () => opened.resolve(), { once: true });
      socket.addEventListener(
        "error",
        () => opened.reject(new Error("the token's live socket did not open")),
        { once: true }
      );
      await opened.promise;
      for (const [sub, view] of [
        ["scope-inbox", { kind: "inbox" }],
        ["scope-credentials", { kind: "credential_requests" }],
        ["scope-agents", { kind: "agents", all: true }],
        ["scope-too-many", { kind: "agents", query: tooMany }],
      ] as const)
        socket.send(JSON.stringify({ type: "subscribe", sub, view }));
    }, query);
    await byDeadline(
      "scope refusals and the agents snapshot",
      Date.now(),
      LOAD_MS,
      () => ({
        inbox: frames.of("inbox")[0]?.frame,
        credentials: frames.of("credential_requests")[0]?.frame,
        agents: frames.of("agents", { all: true })[0]?.frame,
        tooMany: frames.of("agents", { query })[0]?.frame,
      }),
      (answer) =>
        answer.inbox?.type === "error" &&
        answer.credentials?.type === "error" &&
        answer.agents?.type === "snapshot" &&
        answer.tooMany?.type === "error"
    );
    expect(frames.of("inbox")[0]?.frame).toMatchObject({ code: "OAUTH_SCOPE_REQUIRED" });
    expect(frames.of("credential_requests")[0]?.frame).toMatchObject({
      code: "OAUTH_SCOPE_REQUIRED",
    });
    expect(agentsBody(frames.body("agents", { all: true })).agents).toHaveLength(20);
    const refusal = frames.of("agents", { query })[0]?.frame;
    expect(refusal).toMatchObject({ type: "error", code: "INVALID_QUERY" });
    const read = await page.request.get(`/api/v1/agents/states?${query}`);
    expect(read.status()).toBe(400);
    expect(await read.json()).toMatchObject({ code: "INVALID_QUERY" });
  } finally {
    await context.close();
  }
});

/** Separate tabs keep scoped, all-states and all-seen readers alive simultaneously. */
async function rosterReaders(browser: Browser, sessions: FakeSession[], drawn = sessions) {
  const host = await scopedIssue(drawn);
  const scoped = await openReader(browser, "alice", `/issues/${host.key}/conversation`);
  await expandedComment(scoped.page, host.references);
  await scopedSnapshot(
    scoped,
    drawn.map((row) => row.session_id)
  );
  const all = await openReader(browser, "alice", await allAgentsPage(nth(sessions, 0).session_id));
  await snapshotOf(all.frames, "agents", Date.now());
  const seen = await openReader(browser, "alice", "/agents");
  await snapshotOf(seen.frames, "agents", Date.now());
  // Wait for the seeded roster, not merely a cached first snapshot; otherwise its catch-up
  // join can be mistaken for the heartbeat the next step drives.
  const ids = sessions.map((session) => session.session_id).sort();
  const scopedIds = sessions
    .filter((session) => drawn.some((name) => name.session_id === session.session_id))
    .map((session) => session.session_id)
    .sort();
  await byDeadline(
    "the seeded roster reaches all three views",
    Date.now(),
    LOAD_MS,
    () => ({
      scoped: agentsBody(scoped.frames.body("agents")),
      all: agentsBody(all.frames.body("agents")),
      seen: agentsBody(seen.frames.body("agents")),
    }),
    (body) =>
      isDeepStrictEqual(body.scoped.agents.map((row) => row.session_id).sort(), scopedIds) &&
      isDeepStrictEqual(body.all.agents.map((row) => row.session_id).sort(), ids) &&
      isDeepStrictEqual(body.seen.agents.map((row) => row.session_id).sort(), ids) &&
      sessions.every((session) => body.seen.last_seen[session.session_id] === session.last_seen)
  );
  return {
    host,
    scoped,
    all,
    seen,
    close: async () => {
      await scoped.context.close();
      await all.context.close();
      await seen.context.close();
    },
  };
}

// SLOW(>=2s): join, state change and departure each wait for the stored roster's five-second refresh.
test("roster: listener change", async ({ browser }) => {
  test.setTimeout(90_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(3);
  await setLiveSessions(sessions.slice(0, 2));
  const readers = await rosterReaders(browser, sessions.slice(0, 2), sessions);
  try {
    for (const step of ["join", "state", "leave"] as const) {
      const from = Date.now();
      if (step === "join") await setLiveSessions(sessions);
      else if (step === "state") await setSessionState(nth(sessions, 2).session_id, "unresponsive");
      else await setLiveSessions(sessions.slice(0, 2));
      for (const reader of [readers.scoped, readers.all]) {
        await agentChange(reader, from, `${step} reaches scoped and all`, (body) => {
          const row = body.agents.find((r) => r.session_id === nth(sessions, 2).session_id);
          return step === "leave"
            ? row === undefined
            : row?.state === (step === "state" ? "unresponsive" : "live");
        });
      }
    }
  } finally {
    await readers.close();
  }
});

// SLOW(>=2s): each ordinary view is watched for the check's full 20-second no-frame window.
test("roster: heartbeat", async ({ browser }) => {
  test.setTimeout(110_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(3);
  await setLiveSessions(sessions);
  const readers = await rosterReaders(browser, sessions);
  try {
    for (const move of ["heartbeat", "tmux"] as const) {
      const before = readers.all.frames.of("agents").length;
      const from = Date.now();
      const seen = Date.now() + 1000;
      const place = {
        layout: "b262,80x24,0,0,1",
        pane_id: "%1",
        pane_index: 1,
        server_pid: "4242",
        session_name: "main",
        socket: "/tmp/tmux-fixture/default",
        window_id: "@1",
        window_index: 1,
        window_name: "agents",
        zoomed: false,
      };
      if (move === "heartbeat") {
        sessions[0] = { ...nth(sessions, 0), last_seen: seen };
        await setSessionLastSeen(nth(sessions, 0).session_id, seen);
      } else {
        sessions[0] = { ...nth(sessions, 0), tmux_place: place };
        await setLiveSessions(sessions);
      }
      const changed = await agentChange(
        readers.seen,
        from,
        `${move} sends only its seen entry`,
        (body) =>
          move === "heartbeat"
            ? body.last_seen[nth(sessions, 0).session_id] === seen
            : isDeepStrictEqual(body.tmux_place[nth(sessions, 0).session_id], place)
      );
      expect(changed.frame.type).toBe("delta");
      if (changed.frame.type !== "delta") throw new Error("no heartbeat delta");
      expect(changed.frame.items.agents?.upsert ?? []).toEqual([]);
      expect(changed.frame.items.agents?.remove ?? []).toEqual([]);
      expect(
        Object.keys(
          move === "heartbeat"
            ? (changed.frame.maps.last_seen ?? {})
            : (changed.frame.maps.tmux_place ?? {})
        )
      ).toEqual([nth(sessions, 0).session_id]);
      await quietFor(
        `${move} sends no ordinary roster frame`,
        Math.max(0, 20_000 - (Date.now() - from)),
        () => readers.all.frames.of("agents").length,
        (count) => count === before
      );
    }
  } finally {
    await readers.close();
  }
});

// SLOW(>=2s): event marks must update seen maps within five seconds on the real server.
test("roster: Dispatch events", async ({ browser }) => {
  test.setTimeout(60_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(3);
  await setLiveSessions(sessions);
  const readers = await rosterReaders(browser, sessions);
  try {
    const id = nth(sessions, 0).session_id;
    const author = { as: "agent" as const, actor: { id, kind: "session" as const } };
    const opened = Date.now();
    await createAsk(readers.host.key, { question: "Will the session's count move?" }, author);
    await agentChange(
      readers.seen,
      opened,
      "the author's open_asks rises",
      (body) => body.open_asks[id] === 1,
      INBOX_DELAY_MS
    );
    const closed = Date.now();
    await patchIssue(readers.host.key, { status: "done" });
    await agentChange(
      readers.seen,
      closed,
      "closing the issue clears open_asks",
      (body) => (body.open_asks[id] ?? 0) === 0,
      INBOX_DELAY_MS
    );
    const activity = agentsBody(readers.seen.frames.body("agents")).last_activity[id];
    const wrote = Date.now();
    await createComment(readers.host.key, { body: "A new session event." }, author);
    await agentChange(
      readers.seen,
      wrote,
      "the session event advances last_activity",
      (body) => body.last_activity[id] !== undefined && body.last_activity[id] !== activity,
      INBOX_DELAY_MS
    );
  } finally {
    await readers.close();
  }
});

// SLOW(>=2s): the listener's down and refilling answers each wait for a real stored-answer refresh.
test("roster: listener silence", async ({ browser }) => {
  test.setTimeout(60_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(3);
  await setLiveSessions(sessions);
  const readers = await rosterReaders(browser, sessions);
  try {
    const before = agentsBody(readers.scoped.frames.body("agents")).agents;
    for (const state of ["down", "refilling"] as const) {
      const from = Date.now();
      await setListsState(state, { retryAfterSeconds: 1 });
      const frame = await agentChange(
        readers.scoped,
        from,
        `listener says ${state}`,
        (body) => body.listener === (state === "down" ? "unreachable" : "refilling")
      );
      expect(agentsBody(frame.body).agents).toEqual(before);
    }
  } finally {
    await readers.close();
  }
});

// SLOW(>=2s): the check counts one process's listener reads for a full 60 seconds with three tabs.
test("roster: one listener read", async ({ browser }) => {
  test.setTimeout(110_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(3);
  await setLiveSessions(sessions);
  const readers = await rosterReaders(browser, sessions);
  try {
    const count = async () =>
      (await listMetrics()).counted(LIST_COUNTERS.reads, { kind: "agents", source: "listener" });
    const before = await count();
    await quietFor(
      "at most thirteen listener reads in sixty seconds",
      60_000,
      count,
      (now) => now - before <= 13
    );
    atLeastOne((await count()) - before, "periodic listener reads");
  } finally {
    await readers.close();
  }
});

// SLOW(>=2s): three sets, a deliberately stale held delta, ten seconds back at A and a two-second watch.
test("roster: set change", async ({ browser }) => {
  test.setTimeout(100_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(6);
  await setLiveSessions(sessions);
  const host = await scopedIssue(sessions.slice(0, 3));
  const next = await issue("ROSTER", "The smaller scoped set");
  const nextReferences = await createComment(next.key, {
    body: sessions
      .slice(0, 2)
      .map((session) => `dispatch://agent/${session.session_id}`)
      .join(" "),
  });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const frames = listFrames(page);
    const reader = { context, page, frames, errors: pageErrors(page) };
    const requests = listRequests(page);
    let old: string | undefined;
    const held: { route: WebSocketRoute; message: string | Buffer }[] = [];
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      const server = route.connectToServer();
      server.onClose((code, reason) => route.close({ code, reason }));
      server.onMessage((message) => {
        const frame = JSON.parse(String(message)) as LiveServerFrame;
        if ("sub" in frame && frame.sub === old) held.push({ route, message });
        else route.send(message);
      });
    });
    await page.goto(`/issues/${host.key}/conversation`);
    await expandedComment(page, host.references);
    const initial = await scopedSnapshot(
      reader,
      sessions.slice(0, 3).map((s) => s.session_id)
    );
    expect(agentsBody(initial.body).agents).toHaveLength(3);
    old = initial.frame.sub;
    const moved = Date.now();
    await setSessionState(nth(sessions, 0).session_id, "unresponsive");
    await byDeadline(
      "the old sub's B delta is held",
      moved,
      ROSTER_DELAY_MS,
      () => held,
      (pending) =>
        pending.some(({ message }) => {
          const frame = JSON.parse(String(message)) as LiveServerFrame;
          return (
            frame.type === "delta" &&
            frame.items.agents?.upsert.some((r) => r.state === "unresponsive") === true
          );
        })
    );
    await setSessionState(nth(sessions, 0).session_id, "live");
    await quietFor(
      "the tab still shows A while old frames stay held",
      10_000,
      () =>
        page
          .locator(`[data-agent-name="${nth(sessions, 0).session_id}"]`)
          .first()
          .getAttribute("data-agent-state"),
      (state) => state === "running"
    );
    const firstCount = frames.of("agents").length;
    const addition = await createComment(host.key, {
      body: sessions
        .slice(3)
        .map((session) => `dispatch://agent/${session.session_id}`)
        .join(" "),
    });
    await expandedComment(page, addition.id);
    const expanded = await scopedSnapshot(
      reader,
      sessions.map((s) => s.session_id)
    );
    expect(expanded.frame.type).toBe("delta");
    if (expanded.frame.type !== "delta") throw new Error("set change answered no delta");
    expect(expanded.frame.items.agents?.upsert.map((r) => r.session_id).sort()).toEqual(
      sessions
        .slice(3)
        .map((s) => s.session_id)
        .sort()
    );
    expect(expanded.frame.items.agents?.remove ?? []).toEqual([]);
    expect(
      frames
        .of("agents")
        .slice(firstCount)
        .filter((f) => f.frame.sub === expanded.frame.sub)
    ).toHaveLength(1);
    await navigateInApp(page, `/issues/${next.key}/conversation`);
    await expandedComment(page, nextReferences.id);
    const smaller = await scopedSnapshot(
      reader,
      sessions.slice(0, 2).map((s) => s.session_id)
    );
    expect(smaller.frame.type).toBe("delta");
    if (smaller.frame.type !== "delta") throw new Error("smaller set answered no delta");
    expect(smaller.frame.items.agents?.upsert ?? []).toEqual([]);
    expect(smaller.frame.items.agents?.remove.slice().sort()).toEqual(
      sessions
        .slice(2)
        .map((s) => s.session_id)
        .sort()
    );
    const stale = held.find(({ message }) => {
      const frame = JSON.parse(String(message)) as LiveServerFrame;
      return (
        frame.type === "delta" &&
        frame.items.agents?.upsert.some((row) => row.state === "unresponsive") === true
      );
    });
    if (stale === undefined) throw new Error("UNKNOWN: the old sub's B delta was not held");
    // Release B alone. Releasing its later A correction too would hide a client that accepts
    // frames from a subscription it already replaced.
    stale.route.send(stale.message);
    old = undefined;
    await quietFor(
      "the old sub cannot put X back at B",
      2_000,
      () =>
        page
          .locator(`[data-agent-name="${nth(sessions, 0).session_id}"]`)
          .first()
          .getAttribute("data-agent-state"),
      (state) => state === "running"
    );
    expect(agentsBody(smaller.body).agents).toEqual(
      await statesRoute(page, "query" in smaller.view ? smaller.view.query : "")
    );
    expect(requests).toEqual([]);
    expect(reader.errors).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the scoped role-only view follows the listener's new holder within ten seconds.
test("roster: role holder", async ({ browser }) => {
  test.setTimeout(60_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(6);
  await setLiveSessions(sessions);
  await createProject({ key: "ROLE", name: "Role view" });
  const host = await issue("ROLE", "Who holds planner?");
  const comment = await createComment(host.key, { body: "Ask dispatch://role/planner to look." });
  const reader = await openReader(browser, "alice", `/issues/${host.key}/conversation`);
  try {
    await expandedComment(reader.page, comment.id);
    const before = await scopedSnapshot(reader, [], "planner");
    await byDeadline(
      "the seeded planner holder reaches the role scope",
      Date.now(),
      LOAD_MS,
      () => agentsBody(reader.frames.body("agents")).agents.map((row) => row.session_id),
      (ids) => isDeepStrictEqual(ids, [nth(sessions, 5).session_id])
    );
    sessions[5] = { ...nth(sessions, 5), roles: [] };
    sessions[4] = { ...nth(sessions, 4), roles: ["planner"] };
    const from = Date.now();
    await setLiveSessions(sessions);
    await agentChange(reader, from, "the role-only scope follows Q instead of P", (body) =>
      isDeepStrictEqual(
        body.agents.map((row) => row.session_id),
        [nth(sessions, 4).session_id]
      )
    );
    expect(
      new URLSearchParams("query" in before.view ? before.view.query : "").getAll("id")
    ).toEqual([]);
  } finally {
    await reader.context.close();
  }
});

// SLOW(>=2s): ten outside sessions join, change and leave, then the scoped no-frame window lasts 20 s.
test("roster: other sessions", async ({ browser }) => {
  test.setTimeout(100_000);
  await setListSettings({ roster_stored: true });
  const sessions = rosterSessions(13);
  await setLiveSessions(sessions.slice(0, 3));
  const readers = await rosterReaders(browser, sessions.slice(0, 3));
  try {
    const before = readers.scoped.frames.of("agents").length;
    for (const step of ["join", "state", "leave"] as const) {
      const from = Date.now();
      if (step === "join") await setLiveSessions(sessions);
      else if (step === "state") {
        for (const session of sessions.slice(3))
          await setSessionState(session.session_id, "unresponsive");
      } else await setLiveSessions(sessions.slice(0, 3));
      await agentChange(readers.all, from, `the all view gets outside ${step}`, (body) =>
        step === "leave"
          ? body.agents.length === 3
          : step === "join"
            ? body.agents.length === 13
            : body.agents.filter((row) => row.state === "unresponsive").length === 10
      );
      expect(readers.scoped.frames.of("agents")).toHaveLength(before);
    }
    await quietFor(
      "outside sessions send the scoped view no frame",
      20_000,
      () => readers.scoped.frames.of("agents").length,
      (count) => count === before
    );
  } finally {
    await readers.close();
  }
});

for (const gap of ["rotate", "restart", "unreadable revisions"] as const) {
  // c-gap: the Inbox's three lists and events, beside a routed delivery subscription on its socket.
  // SLOW(>=2s): closes a real socket and observes each resume after writes made while it is closed.
  test(`gap: ${gap}`, async ({ browser }) => {
    test.setTimeout(75_000);
    const sources = await seedListGapSources();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const frames = listFrames(page);
      const errors = pageErrors(page);
      const requests = listRequests(page);
      const wire = await listGapSocket(
        page,
        { kind: "legion_issue", issue: sources.issue.key },
        gap === "unreadable revisions"
      );
      await page.goto("/");
      for (const kind of ["agents", "credential_requests", "inbox"] as const)
        await snapshotOf(frames, kind, Date.now());
      await byDeadline(
        "delivery and events have started",
        Date.now(),
        LOAD_MS,
        () => wire.received,
        (taken) => taken.some((f) => f.type === "events_start") && wire.deliveryFrames.length === 1
      );
      await expect(inboxRow(page, sources.ask.id).locator("[data-inbox-owner]")).toContainText(
        sources.issue.title
      );
      const mark = wire.sent.length;
      wire.hold();
      if (gap === "restart") await disconnectLiveSockets();
      else await rotateLiveSockets();
      await byDeadline(
        "the reconnect is held before its server connection",
        Date.now(),
        LOAD_MS,
        wire.blocked,
        Boolean
      );
      expect(wire.codes).toContain(gap === "restart" ? 1012 : 4001);
      const changed = await moveListGapSources(sources, 0);
      const resumed = Date.now();
      const before = new Map(
        (["agents", "credential_requests", "inbox"] as const).map((kind) => [
          kind,
          frames.of(kind).length,
        ])
      );
      wire.release();
      await Promise.all(
        (["agents", "credential_requests", "inbox"] as const).map(async (kind) => {
          const delay =
            kind === "agents"
              ? ROSTER_DELAY_MS
              : kind === "inbox"
                ? INBOX_DELAY_MS
                : DECISION_DELAY_MS;
          const frame = await untilFrame(
            frames,
            kind,
            `${kind} resumes its moved row`,
            resumed,
            delay,
            (body) =>
              kind === "agents"
                ? agentsBody(body).agents.some((r) => r.title === changed.title)
                : kind === "inbox"
                  ? inboxBody(body).asks.some((r) => r.issue?.title === changed.title)
                  : !recordIds(body).includes(changed.removed)
          );
          expect(frame.frame.type).toBe(
            gap === "unreadable revisions" && kind === "inbox" ? "snapshot" : "delta"
          );
          if (frame.frame.type === "delta") {
            if (kind === "agents") {
              expect(frame.frame.items.agents?.upsert.map((r) => r.session_id)).toEqual([
                sources.sessions[0]?.session_id,
              ]);
              expect(frame.frame.items.agents?.remove ?? []).toEqual([]);
            } else if (kind === "inbox") {
              expect(frame.frame.items.asks?.upsert.map((r) => r.id)).toEqual([sources.ask.id]);
              expect(frame.frame.items.asks?.remove ?? []).toEqual([]);
            } else {
              expect(frame.frame.items.pending?.upsert ?? []).toEqual([]);
              expect(frame.frame.items.pending?.remove).toEqual([changed.removed]);
            }
          }
          if (frame.frame.type === "error") throw new Error(frame.frame.message);
          const seq = Number(frame.frame.seq);
          const key =
            frame.view.kind === "agents"
              ? `agents ${"query" in frame.view ? frame.view.query : "all"}${frame.view.seen ? " seen" : ""}`
              : kind;
          const rows =
            kind === "agents"
              ? agentsBody(frame.body).agents.length
              : kind === "inbox"
                ? askIds(frame.body).length
                : recordIds(frame.body).length;
          await byDeadline(
            `the page applies the resumed ${kind} projection`,
            resumed,
            delay,
            async () => {
              // One poll of byDeadline, which asks again every 50 ms and reads a throw as not
              // yet, so no single report decides the step before its deadline.
              const report = (await reportedListViews(page))[key];
              if (report === undefined) throw new Error(`UNKNOWN: the page reports no ${key} view`);
              atLeastOne(report.rows, `${key}'s held rows`);
              atLeastOne(report.projected, `${key}'s projected rows`);
              return report;
            },
            (report) => report.seq === seq && report.rows === rows && report.projected === rows
          );
          if (kind === "inbox") {
            await expect(
              inboxRow(page, sources.ask.id).locator("[data-inbox-owner]")
            ).toContainText(changed.title, { timeout: Math.max(1, resumed + delay - Date.now()) });
          } else if (kind === "agents") {
            await expect(
              page.locator(`[data-agent-name="${sources.sessions[0]?.session_id}"]`).first()
            ).toContainText(changed.title, { timeout: Math.max(1, resumed + delay - Date.now()) });
          }
          expect(
            Date.now() - resumed,
            `${kind}'s projection and drawing meet its delay`
          ).toBeLessThanOrEqual(delay);
        })
      );
      for (const kind of ["agents", "credential_requests", "inbox"] as const) {
        expect(frames.of(kind).slice(before.get(kind))).toHaveLength(1);
      }
      await byDeadline(
        "events and delivery resume independently",
        resumed,
        LOAD_MS,
        () => wire.received,
        (taken) =>
          taken.filter((f) => f.type === "events_start").length === 2 &&
          taken.some(
            (f) =>
              f.type === "event" &&
              f.event.type === "issue.updated" &&
              f.event.payload.key === sources.issue.key &&
              f.event.payload.title === changed.title
          )
      );
      // This delivery body did not move. At the base, that resume owes no delta; a list's
      // unusable revisions must not cause it to answer a second snapshot either.
      expect(wire.deliveryFrames).toHaveLength(1);
      expect(wire.sent.slice(mark)).toContainEqual(
        expect.objectContaining({
          type: "subscribe",
          sub: "gap-delivery",
          resume: expect.objectContaining({ seq: "0" }),
        })
      );
      const events = wire.sent
        .slice(mark)
        .find((f) => f.type === "subscribe" && f.view.kind === "events");
      expect(events).toHaveProperty("resume.since");
      const start = wire.received.filter((f) => f.type === "events_start").at(-1);
      expect(start).toMatchObject({ replay_complete: true });
      expect(requests).toEqual([]);
      expect(frames.faults).toEqual([]);
      expect(errors).toEqual([]);
    } finally {
      await context.close();
    }
  });
}

/** The event-log columns that prove the API's inherited-priority write was one transaction. */
interface BurstEvent {
  readonly id: string;
  readonly issue: string;
  readonly transaction: string;
}

/** Only API writes seed the tree. Batches drain their eight requests even when one fails, so a
 *  failed setup leaves no worker making writes during the next row's reset. */
async function seedBurstTree() {
  const began = Date.now();
  await createProject({ key: "BURST", name: "Burst source" });
  await createProject({ key: "HELD", name: "Held source" });
  const parent = await issue("BURST", "Parent of the priority burst", { priority: 3 });
  const children: string[] = [];
  for (let start = 0; start < 2_499; start += 8) {
    const batch = await Promise.allSettled(
      Array.from({ length: Math.min(8, 2_499 - start) }, (_, offset) =>
        issue("BURST", `Inherited child ${start + offset}`, { parent: parent.key })
      )
    );
    for (const answer of batch) {
      if (answer.status === "rejected") throw answer.reason;
      children.push(answer.value.key);
    }
  }
  const grandchild = await issue("BURST", "Grandchild at the end of the priority burst", {
    parent: nth(children, 0),
  });
  const ask = await createAsk(grandchild.key, {
    question: "Does the inherited priority reach both readers?",
  });
  const other = await issue("HELD", "The older event write");
  const elapsed = Date.now() - began;
  console.log(
    `c-burst API seed: ${elapsed} ms; 2502 issues and one ask; at most 8 requests at once`
  );
  expect(children).toHaveLength(2_499);
  expect(grandchild.priority).toBeNull();
  expect(grandchild.resolved_priority).toBe(3);
  return { parent, children, grandchild, ask, other };
}

// c-burst: the last of 2501 inherited events must mark both logical Inbox views before the horizon.
// SLOW(>=2s): API-seeds 2500 descendants, then observes three bounded read-ahead pages under a hold.
test("inbox: burst", async ({ browser }) => {
  // The first run measures the API seed; its observed complete duration sets the final setup guard.
  test.setTimeout(900_000);
  const sources = await seedBurstTree();
  const orderedRestarts = new Map<Page, bigint>();
  const recordFeed = async (page: Page) => {
    page.on("websocket", (socket) => {
      if (!isLiveSocketUrl(new URL(socket.url()))) return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as LiveServerFrame;
        if (frame.type === "events_start" && !frame.replay_complete && /^\d+$/.test(frame.since)) {
          orderedRestarts.set(page, BigInt(frame.since));
        }
      });
    });
  };
  const r = await openReader(browser, "alice", "/", recordFeed);
  const m = await openReader(browser, "bob", "/", recordFeed);
  const readers = [
    { tab: r, login: "alice" },
    { tab: m, login: "bob" },
  ];
  let held: ParkedWrite<unknown> | undefined;
  try {
    for (const { tab } of readers) {
      const initial = await snapshotOf(tab.frames, "inbox", Date.now());
      atLeastOne(askIds(initial.body).length, "the burst reader's initial ask rows");
      expect(askIds(initial.body)).toEqual([sources.ask.id]);
      expect(askRow(initial.body, sources.ask.id)?.resolved_priority).toBe(3);
    }
    await inboxBaseline([r.frames, m.frames], sources.grandchild.key);
    const beforeSeq = new Map(
      readers.map(({ tab }) => {
        const last = tab.frames.of("inbox").at(-1);
        if (last === undefined || last.frame.type === "error")
          throw new Error("UNKNOWN: no Inbox baseline");
        return [tab, Number(last.frame.seq)];
      })
    );
    held = await parked("burst-horizon", { issue: sources.other.key, type: "issue.updated" }, () =>
      patchIssue(sources.other.key, { title: "The older event is still held" })
    );
    const visibleHead = await sql("select coalesce(max(id), 0)::text from events");
    expect(visibleHead).toMatch(/^\d+$/);
    const before = await listMetrics();
    await patchIssue(sources.parent.key, { priority: 1 });
    // The five-second checks all start after PATCH answers, never during the API seed or PATCH.
    const answered = Date.now();
    const rows: BurstEvent[] = JSON.parse(
      await sql(`
      select coalesce(jsonb_agg(jsonb_build_object(
        'id', e.id::text, 'issue', e.issue_key, 'transaction', e.xmin::text
      ) order by e.id), '[]'::jsonb)::text
      from events e join issues i on i.key = e.issue_key
      where e.id > ${visibleHead} and i.project_key = 'BURST' and e.type = 'issue.updated'
    `)
    );
    atLeastOne(rows.length, "the priority burst's committed event rows");
    expect(rows).toHaveLength(2_501);
    expect(
      new Set(rows.map((row) => row.transaction)).size,
      "one transaction for every burst event"
    ).toBe(1);
    expect(rows.map((row) => row.issue).sort()).toEqual(
      [sources.parent.key, ...sources.children, sources.grandchild.key].sort()
    );
    expect(rows.at(-1)?.issue, "the sole grandchild is the last inherited event").toBe(
      sources.grandchild.key
    );
    const ids = rows.map((row) => row.id);
    const burst = new Set(ids);
    const snapshots = await Promise.all(
      readers.map(({ tab, login }) =>
        byDeadline(
          `the burst reaches ${login}'s view and hands it every event exactly once`,
          answered,
          INBOX_DELAY_MS,
          async () => {
            const [route, applied, marks] = await Promise.all([
              inboxRoute(login),
              reportedListViews(tab.page),
              getListEventMarks({ reader: personReader(login), kind: "inbox" }),
            ]);
            if (marks.events === null) {
              throw new Error(`UNKNOWN: ${login}'s list event log is null before release`);
            }
            const last = tab.frames.of("inbox").at(-1);
            const matching = marks.events.filter((id) => burst.has(id));
            atLeastOne(matching.length, `burst event ids handed to ${login}`);
            return {
              handed: matching.length,
              unique: new Set(matching).size,
              priority: askRow(last?.body, sources.ask.id)?.resolved_priority,
              route,
              applied: applied.inbox,
              marks: marks.events,
              matching,
              last,
            };
          },
          ({ route, applied, matching, unique, last }) =>
            last !== undefined &&
            last.frame.type !== "error" &&
            Number(last.frame.seq) > (beforeSeq.get(tab) ?? 0) &&
            applied?.seq === Number(last.frame.seq) &&
            askRow(last.body, sources.ask.id)?.resolved_priority === 1 &&
            isDeepStrictEqual(inboxBody(last.body).asks, route) &&
            matching.length === ids.length &&
            unique === ids.length
        )
      )
    );
    for (const snapshot of snapshots) {
      atLeastOne(snapshot.matching.length, "burst event ids handed to one reader");
      expect(snapshot.matching.slice().sort()).toEqual(ids.slice().sort());
    }
    expect((await eventHold("burst-horizon")).parked, "the other project's write stays held").toBe(
      true
    );
    const counted = await byDeadline(
      "three bounded statements in three relay turns",
      answered,
      INBOX_DELAY_MS,
      async () => {
        const metrics = await listMetrics();
        return {
          statements: atLeastOne(
            metrics.count(LIST_COUNTERS.readAheadStatements) -
              before.count(LIST_COUNTERS.readAheadStatements),
            "read-ahead statements for the burst"
          ),
          turns: atLeastOne(
            metrics.count(LIST_COUNTERS.readAheadTurns) -
              before.count(LIST_COUNTERS.readAheadTurns),
            "relay turns reading ahead for the burst"
          ),
          metrics,
        };
      },
      (counts) => counts.statements === 3 && counts.turns === 3
    );
    expect(counted.statements).toBe(3);
    expect(counted.turns).toBe(3);
    const orderedBefore = counted.metrics.count(LIST_COUNTERS.marksOrdered);
    await held.release();
    const released = Date.now();
    held = undefined;
    const heldId = await sql(`
      select id::text from events where id > ${visibleHead}
        and issue_key = ${sqlLiteral(sources.other.key)} and type = 'issue.updated'
    `);
    if (!/^\d+$/.test(heldId))
      throw new Error(`UNKNOWN: the released write has no single event id: ${heldId}`);
    const lastId = nth(ids, ids.length - 1);
    await byDeadline(
      "the safe horizon and both ordered feeds pass the burst",
      released,
      LOAD_MS,
      async () => {
        const response = await r.page.request.get("/auth/whoami");
        if (!response.ok()) throw new Error(`whoami failed: ${response.status()}`);
        const body: { event_head: string } = await response.json();
        return {
          head: body.event_head,
          // A 2501-event burst can overflow the 64-event live buffer and the 256-event replay.
          // An incomplete restart then starts after the relay's published cursor, without
          // replaying lastId as an event frame. Both are real ordered-feed progress.
          delivered: readers.every(
            ({ tab }) =>
              tab.frames.events.some((frame) => frame.id === lastId) ||
              (orderedRestarts.get(tab.page) ?? 0n) >= BigInt(lastId)
          ),
        };
      },
      ({ head, delivered }) => /^\d+$/.test(head) && BigInt(head) >= BigInt(lastId) && delivered
    );
    const final = await Promise.all(
      readers.map(({ login }) => getListEventMarks({ reader: personReader(login), kind: "inbox" }))
    );
    for (const [index, { events }] of final.entries()) {
      if (events === null) {
        throw new Error(
          `UNKNOWN: ${nth(readers, index).login}'s list event log is null after release`
        );
      }
      const previous = nth(snapshots, index).marks;
      expect(events.slice(0, previous.length), "the log keeps its pre-release prefix").toEqual(
        previous
      );
      atLeastOne(events.length - previous.length, "event ids handed after the horizon moves");
      expect(
        events.slice(previous.length),
        "only the held write joins the log after the horizon moves"
      ).toEqual([heldId]);
      const matching = events.filter((id) => burst.has(id));
      atLeastOne(matching.length, "burst event ids retained after the horizon moves");
      expect(matching).toHaveLength(2_501);
      expect(new Set(matching).size).toBe(2_501);
    }
    const ordered = (await listMetrics()).count(LIST_COUNTERS.marksOrdered) - orderedBefore;
    atLeastOne(ordered, "marks from the ordered feed after release");
    expect(ordered).toBe(1);
    for (const { tab } of readers) {
      expect(tab.frames.faults).toEqual([]);
      expect(tab.errors).toEqual([]);
    }
  } finally {
    await held?.release();
    await r.context.close();
    await m.context.close();
  }
});
