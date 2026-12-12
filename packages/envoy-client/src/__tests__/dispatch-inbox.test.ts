import { afterAll, afterEach, beforeEach, describe, expect, setSystemTime, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// `dispatch inbox` against a stub Dispatch: the three routes the Inbox page reads, the one read in
// two of its states among them, answered as the server answers them, so the test pins the lines
// the command prints rather than the renderer's own idea of them.

const makeDirectory = temporaryDirectories("dispatch-inbox");

/** The Dispatch bearer the command is handed. */
const TOKEN = fixtureSecret("dsp");

const VIEWER = "alice@example.com";
const SNOOZED_ID = "33333333-3333-4333-8333-333333333333";

/** An ask row of the one read, with the fields the summary reads; the thread and the rest of an
 *  ask ride along in the real answer and are not read here. */
function inboxRow(row: Record<string, unknown>): Record<string, unknown> {
  return {
    author: { kind: "session", id: "ses-9" },
    kind: "question",
    options: [],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    opened_event_id: 1,
    created_at: "2026-11-01T00:00:00Z",
    edited_at: null,
    priority: null,
    snoozed_until: null,
    thread: { replies: [], edits: [], answers: [], followers: [] },
    ...row,
  };
}

/** The asks the stub lists: two the person must answer, one the person deferred, one an agent
 *  owes, and one on a project document, which the renderer names by its slug. Within each band
 *  the command prints them in the order written here, the command's own order (`inboxAskOrder`):
 *  the stub answers them reversed (`askEntries`), so the command orders them itself. */
const ROWS = [
  inboxRow({
    id: "11111111-1111-4111-8111-111111111111",
    issue_key: "DSP-1",
    issue: { key: "DSP-1", title: "Native workspace", assignee: VIEWER },
    priority: 1,
    question: "Which store do we keep?",
    waiting_on: "human",
  }),
  inboxRow({
    id: "22222222-2222-4222-8222-222222222222",
    issue_key: "DSP-2",
    issue: { key: "DSP-2", title: "The second one", assignee: VIEWER },
    priority: 2,
    kind: "approval",
    question: `Approve spec.md (version 3)? ${"x".repeat(90)}`,
    waiting_on: "human",
  }),
  inboxRow({
    id: SNOOZED_ID,
    issue_key: "DSP-3",
    issue: { key: "DSP-3", title: "The deferred one", assignee: VIEWER },
    priority: 3,
    question: "Does the export still need its nightly run?",
    waiting_on: "human",
    snoozed_until: "2099-01-01T00:00:00Z",
  }),
  inboxRow({
    id: "44444444-4444-4444-8444-444444444444",
    issue_key: "DSP-4",
    issue: { key: "DSP-4", title: "The agent's turn", assignee: VIEWER },
    priority: 0,
    question: "Running the migration now.",
    waiting_on: "agent",
  }),
  inboxRow({
    id: "55555555-5555-4555-8555-555555555555",
    issue_key: null,
    document: { project: "CORE", slug: "design-notes", name: "design.md" },
    question: "Is this still the plan?",
    waiting_on: "agent",
  }),
];

/** One entry of the one read around `row`, as its `inbox` and `unread` states answer it: the
 *  node, its moment and the row the page draws of it under `field`. */
function entry(
  field: "agent" | "ask" | "thread",
  row: Record<string, unknown>,
  node: { readonly id: unknown; readonly kind: unknown },
  moment: string
): Record<string, unknown> {
  return { [field]: row, moment, node, relations: [] };
}

/** The one read's answer around `entries`, unpaged as the command asks for it. */
function meInboxBody(entries: Record<string, unknown>[], now: number): Record<string, unknown> {
  return {
    person: VIEWER,
    as_of: new Date(now).toISOString(),
    horizon: 1,
    total: entries.length,
    limit: 0,
    offset: 0,
    entries,
  };
}

/** The entries of the asks, newest activity first as the one read lists them: the reverse of the
 *  order written above, each a minute newer than the one written before it. */
function askEntries(): Record<string, unknown>[] {
  return ROWS.map((row, index) =>
    entry(
      "ask",
      row,
      { id: row.id, kind: "ask" },
      new Date(Date.parse("2026-11-01T00:00:00Z") + index * 60_000).toISOString()
    )
  ).reverse();
}

/** The entries of `rows`, thread rows of the one read: an Agent row under `agent`, every other
 *  kind under `thread`, each at its newest reply. */
function threadEntries(rows: Record<string, unknown>[]): Record<string, unknown>[] {
  return rows.map((row) => {
    const reply = row.reply as { readonly created_at: string };
    return row.kind === "agent"
      ? entry("agent", row, { id: row.thread_id, kind: "message" }, reply.created_at)
      : entry("thread", row, { id: row.thread_id, kind: row.kind }, reply.created_at);
  });
}

/** The secrets broker's list as Dispatch relays it, pending rows first: one secret request with
 *  both session ids, its page on the broker and the state and deadline a current broker names;
 *  one machine login with no session, no page and no state, as an older broker sends it, which
 *  is pending; and one secret request whose deadline passed before anybody decided it. */
const PENDING = [
  {
    record_id: "rec-1",
    kind: "agent_secret",
    identifiers: ["github/token", "aws/role"],
    requested_at: "2026-11-02T09:00:00Z",
    session: { request: "ses-7", enrollment: "ses-8" },
    approve_url: "https://broker.example.com/approve/rec-1",
    state: "pending",
    expires_at: "2026-11-02T09:30:00Z",
  },
  {
    record_id: "rec-2",
    kind: "launcher_credential",
    identifiers: ["runner-12"],
    requested_at: "2026-11-02T10:00:00Z",
  },
  {
    record_id: "rec-3",
    kind: "agent_secret",
    identifiers: ["stripe/key"],
    requested_at: "2026-11-01T08:00:00Z",
    session: { request: "ses-7", enrollment: null },
    approve_url: "https://broker.example.com/approve/rec-3",
    state: "expired",
    expires_at: "2026-11-01T08:30:00Z",
  },
];

/** The line `rec-3` prints: the request time, then the mark and the deadline, and no page to
 *  decide it on, though the broker still names one. */
const EXPIRED_LINE =
  "- agent_secret · stripe/key · 2026-11-01T08:00:00Z · expired 2026-11-01T08:30:00Z · session request=ses-7, enrollment=-";

/** A time `ms` before `now`, as the server writes one. */
function ago(now: number, ms: number): string {
  return new Date(now - ms).toISOString();
}

/** The thread rows of the one read's `unread` state, newest reply first: a comment thread on an
 *  issue someone answered, and an agent session's reply to a message the person sent it. Built
 *  when the stub answers, so their ages are read off the clock the command reads, and each
 *  offset sits between two steps so neither age falls to the step below as the test runs. */
function threadRows(now: number): Record<string, unknown>[] {
  return [
    {
      kind: "comment",
      thread_id: "66666666-6666-4666-8666-666666666666",
      ref: "/issues/DSP-6/comments/66666666-6666-4666-8666-666666666666",
      subject: "The staging box lost its disk again",
      issue: { key: "DSP-6", title: "Staging keeps falling over" },
      priority: 2,
      project: "DSP",
      read_through: ago(now, 30 * 60_000),
      unread: true,
      unread_count: 2,
      reply: {
        id: "99999999-9999-4999-8999-999999999999",
        kind: "reply",
        author: { kind: "user", id: "bob@example.com" },
        first_line: "I swapped the disk this morning.",
        created_at: ago(now, 5 * 60_000 + 30_000),
      },
    },
    {
      kind: "agent",
      thread_id: "77777777-7777-4777-8777-777777777777",
      ref: "/agents/ses-5/live",
      subject: "Can you take the migration next?",
      session: { id: "ses-5", name: "legion-implementer" },
      unread_reply_ids: ["88888888-8888-4888-8888-888888888888"],
      unread: true,
      unread_count: 1,
      reply: {
        id: "88888888-8888-4888-8888-888888888888",
        kind: "reply",
        author: { kind: "session", id: "ses-5" },
        first_line: "Taking it now.",
        created_at: ago(now, 95 * 60_000),
      },
    },
  ];
}

/** The one read's `unread` answer around thread `rows`. */
function unreadBody(rows: Record<string, unknown>[], now: number): Record<string, unknown> {
  return meInboxBody(threadEntries(rows), now);
}

/** The Unread threads line `stdout` prints for the thread whose page is `ref`, which ends it. */
function threadLine(stdout: string, ref: string): string | undefined {
  return stdout.split("\n").find((line) => line.startsWith("- ") && line.endsWith(` · ${ref}`));
}

/** How the stub answers one read: the rows it lists by default (`LISTED`), or a body and status
 *  of its own, a literal `null` body among them. */
type Answer = typeof LISTED | { readonly status: number; readonly body: unknown };

const LISTED = "listed" as const;
let whoamiAnswer: Answer = LISTED;
let inboxAnswer: Answer = LISTED;
let pendingAnswer: Answer = LISTED;
let unreadAnswer: Answer = LISTED;
const requests: string[] = [];

function refusal(code: string, error: string, status: number): Answer {
  return { status, body: { code, error } };
}

/** The refusal every one of these routes gives a credential that holds no `person` scope. */
const SCOPE_REFUSED = refusal(
  "OAUTH_SCOPE_REQUIRED",
  "this request's credential does not hold the person scope, which this route requires",
  403
);

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const { pathname, search, searchParams } = new URL(request.url);
    requests.push(`${request.method} ${pathname}${search}`);
    const answered = (answer: Answer, listed: unknown): Response =>
      answer === LISTED
        ? Response.json(listed)
        : Response.json(answer.body, { status: answer.status });
    if (pathname === "/api/v1/whoami") {
      return answered(whoamiAnswer, {
        kind: "agent",
        owner: VIEWER,
        service: null,
        scopes: ["person"],
      });
    }
    if (pathname === "/api/v1/me/inbox") {
      const now = Date.now();
      const state = searchParams.get("state");
      // The `inbox` state holds the person's open asks beside their threads, read or not; the
      // command reads its asks alone, and its threads from the `unread` state.
      if (state === "inbox") {
        return answered(
          inboxAnswer,
          meInboxBody([...askEntries(), ...threadEntries(threadRows(now))], now)
        );
      }
      if (state === "unread") return answered(unreadAnswer, unreadBody(threadRows(now), now));
    }
    if (pathname === "/api/v1/credential-requests") {
      return answered(pendingAnswer, { pending: PENDING });
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  },
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  whoamiAnswer = LISTED;
  inboxAnswer = LISTED;
  pendingAnswer = LISTED;
  unreadAnswer = LISTED;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

// A row that holds the clock releases it when its command settles. One that timed out before
// then would leave it held for every later row and file of the process, so each row ends on the
// real clock.
afterEach(() => {
  setSystemTime();
});

async function runInbox(): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    ["inbox"],
    {
      HOME: stateDir,
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => "",
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

describe("dispatch inbox", () => {
  test("prints the counts, the headings in order and each row's fields", async () => {
    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout.trimEnd().split("\n")).toEqual([
      // Needs you: the two asks waiting on the person, and the two credential requests still
      // waiting on a decision; the expired one waits on nobody.
      "Needs you 4",
      "- DSP-1 · P1 · question · Which store do we keep? · dispatch://DSP-1/ask/11111111-1111-4111-8111-111111111111",
      `- DSP-2 · P2 · approval · Approve spec.md (version 3)? ${"x".repeat(51)}… · dispatch://DSP-2/ask/22222222-2222-4222-8222-222222222222`,
      "",
      "Waiting on agents 2",
      "- DSP-4 · P0 · question · Running the migration now. · dispatch://DSP-4/ask/44444444-4444-4444-8444-444444444444",
      "- design-notes · P- · question · Is this still the plan? · dispatch://CORE/artifact/design-notes/ask/55555555-5555-4555-8555-555555555555",
      "",
      "Later 1",
      `- DSP-3 · P3 · question · Does the export still need its nightly run? · dispatch://DSP-3/ask/${SNOOZED_ID}`,
      "",
      "Unread threads 2",
      "- DSP-6 · comment · The staging box lost its disk again · user bob@example.com · 5m · /issues/DSP-6/comments/66666666-6666-4666-8666-666666666666",
      "- legion-implementer · agent · Can you take the migration next? · session ses-5 · 1h · /agents/ses-5/live",
      "",
      // Every request the broker lists, the expired one included, in the broker's order. A
      // pending row prints no deadline, even one the broker names.
      "Credential requests 3",
      "- agent_secret · github/token, aws/role · 2026-11-02T09:00:00Z · session request=ses-7, enrollment=ses-8 · https://broker.example.com/approve/rec-1",
      "- launcher_credential · runner-12 · 2026-11-02T10:00:00Z",
      EXPIRED_LINE,
    ]);
    // The caller's own credential, on the routes the Inbox page reads and no other.
    expect(requests.sort()).toEqual([
      "GET /api/v1/credential-requests?approver=me",
      "GET /api/v1/me/inbox?state=inbox",
      "GET /api/v1/me/inbox?state=unread",
      "GET /api/v1/whoami",
    ]);
  });

  test("a failed credential-request read warns on stderr, counts none and prints the rest", async () => {
    pendingAnswer = refusal("BROKER_UNAVAILABLE", "the secrets broker did not answer", 502);

    const { code, stdout, stderr } = await runInbox();

    expect(code).toBe(0);
    expect(stderr).toBe(
      "dispatch: warning: credential requests could not be read: BROKER_UNAVAILABLE the secrets broker did not answer\n"
    );
    expect(stdout).toContain("Needs you 2\n");
    expect(stdout.trimEnd().endsWith("Credential requests 0")).toBe(true);
    // The asks are the greater part of the Inbox, and one failed read does not cost them.
    expect(stdout).toContain("Waiting on agents 2\n");
    expect(stdout).toContain("Later 1\n");
  });

  test("a null credential-requests body counts 0 and lists nothing", async () => {
    // A Dispatch with no secrets broker configured, which is an ordinary deployment.
    pendingAnswer = { status: 200, body: null };

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("Needs you 2\n");
    expect(stdout.trimEnd().endsWith("Credential requests 0")).toBe(true);
  });

  test("an expired request with no deadline is marked expired alone, and Needs you counts none of a list of expired requests", async () => {
    pendingAnswer = {
      status: 200,
      body: {
        pending: [
          {
            record_id: "rec-9",
            kind: "launcher_credential",
            identifiers: ["runner-9"],
            requested_at: "2026-11-01T07:00:00Z",
            state: "expired",
          },
        ],
      },
    };

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    // The two asks waiting on the person, and no credential request.
    expect(stdout).toContain("Needs you 2\n");
    expect(
      stdout
        .trimEnd()
        .endsWith(
          "Credential requests 1\n- launcher_credential · runner-9 · 2026-11-01T07:00:00Z · expired"
        )
    ).toBe(true);
  });

  // A row whose dispatch_scopes is a list is a Dispatch sign-in, as the web Inbox reads it
  // (CredentialRequestsSection.tsx): its line names it as one, the scopes it asks for and the
  // reason its request gave in place of the session it never names; "no scope" and "gives no
  // reason" where it gives none. Anybody who reaches the broker's device route writes that
  // reason and the named person's agents read it here, so the line marks it as the requester's
  // own words, unchecked, and quotes it as JSON, so a line break stays on its line. The control:
  // a current broker's machine login, whose dispatch_scopes is null, and a secret request beside
  // it print as they did before sign-ins, byte for byte.
  test("a Dispatch sign-in's line names it, the scopes it asks for and its reason; a machine login's and a secret request's are unchanged", async () => {
    const noSession = { request: null, enrollment: null };
    pendingAnswer = {
      status: 200,
      body: {
        pending: [
          {
            record_id: "rec-20",
            kind: "launcher_credential",
            identifiers: ["agentbox-1"],
            requested_at: "2026-11-26T20:00:00Z",
            session: noSession,
            state: "pending",
            dispatch_scopes: ["p0", "person"],
            reason: "the release tool",
          },
          {
            record_id: "rec-21",
            kind: "launcher_credential",
            identifiers: ["agentbox-2"],
            requested_at: "2026-11-26T20:01:00Z",
            session: noSession,
            state: "pending",
            dispatch_scopes: [],
            reason: "",
          },
          {
            record_id: "rec-22",
            kind: "launcher_credential",
            identifiers: ["agentbox-3"],
            requested_at: "2026-11-26T20:02:00Z",
            session: noSession,
            state: "pending",
            dispatch_scopes: ["person"],
            reason: 'two "lines"\nof reason',
          },
          {
            record_id: "rec-23",
            kind: "launcher_credential",
            identifiers: ["agentbox-4"],
            requested_at: "2026-11-26T20:03:00Z",
            session: noSession,
            state: "pending",
            dispatch_scopes: null,
            reason: "",
          },
          { ...PENDING[0], dispatch_scopes: null, reason: "" },
        ],
      },
    };

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout.trimEnd().split("\n").slice(-6)).toEqual([
      "Credential requests 5",
      '- Dispatch sign-in · agentbox-1 · asks for p0, person · 2026-11-26T20:00:00Z · requester\'s words (unchecked): "the release tool"',
      "- Dispatch sign-in · agentbox-2 · asks for no scope · 2026-11-26T20:01:00Z · gives no reason",
      '- Dispatch sign-in · agentbox-3 · asks for person · 2026-11-26T20:02:00Z · requester\'s words (unchecked): "two \\"lines\\"\\nof reason"',
      "- launcher_credential · agentbox-4 · 2026-11-26T20:03:00Z · session request=-, enrollment=-",
      "- agent_secret · github/token, aws/role · 2026-11-02T09:00:00Z · session request=ses-7, enrollment=ses-8 · https://broker.example.com/approve/rec-1",
    ]);
  });

  // dispatch://INFRA-3921 R1: the Inbox gives an expired request no control to approve or deny
  // it, and the web Inbox links an expired row nowhere (CredentialRequestsSection's
  // ExpiredRowLines). The command is a reader of that same list, so an expired secret request's
  // line names no broker page to decide it on, while a pending one's still does.
  test("an expired secret request's line names no page where it could be decided, and a pending one's still does", async () => {
    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    const lines = stdout.trimEnd().split("\n");
    const expired = lines.find((line) => line.includes("stripe/key"));
    const pending = lines.find((line) => line.includes("github/token"));
    expect(expired).toBe(
      "- agent_secret · stripe/key · 2026-11-01T08:00:00Z · expired 2026-11-01T08:30:00Z · session request=ses-7, enrollment=-"
    );
    expect(stdout).not.toContain("https://broker.example.com/approve/rec-3");
    expect(pending?.endsWith(" · https://broker.example.com/approve/rec-1")).toBe(true);
  });

  // The two reads a scope can refuse. GET /api/v1/whoami needs none — it answers every caller
  // its own scopes — so a refusal from it is one the server cannot give and no test fakes.
  test("a scope refusal from either scoped read exits 1 naming the code and the scope", async () => {
    for (const refuse of [
      () => {
        inboxAnswer = SCOPE_REFUSED;
      },
      () => {
        pendingAnswer = SCOPE_REFUSED;
      },
    ]) {
      whoamiAnswer = LISTED;
      inboxAnswer = LISTED;
      pendingAnswer = LISTED;
      refuse();

      const { code, stdout } = await runInbox();

      expect(code).toBe(1);
      expect(stdout).toContain("OAUTH_SCOPE_REQUIRED");
      expect(stdout).toContain("does not hold the person scope");
      expect(stdout).not.toContain("Needs you");
    }
  });

  test("lists a Reply row by its owner and an Agent row by its session, with replier and age", async () => {
    const now = Date.now();
    unreadAnswer = {
      status: 200,
      body: unreadBody(
        [
          {
            kind: "message",
            thread_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
            ref: "/projects/CORE/documents/design-notes",
            subject: "Is the nightly export still ours?",
            document: { project: "CORE", slug: "design-notes", name: "design.md" },
            read_through: ago(now, 3 * 24 * 60 * 60_000),
            unread: true,
            unread_count: 1,
            reply: {
              id: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
              kind: "reply",
              author: { kind: "user", id: "bob@example.com" },
              first_line: "It is, until the new one runs.",
              created_at: ago(now, 2 * 24 * 60 * 60_000 + 60 * 60_000),
            },
          },
          {
            kind: "agent",
            thread_id: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
            ref: "/agents/ses-5/live",
            subject: "Can you take the migration next?",
            session: { id: "ses-5", name: "legion-implementer" },
            unread_reply_ids: ["dddddddd-dddd-4ddd-8ddd-dddddddddddd"],
            unread: true,
            unread_count: 1,
            reply: {
              id: "dddddddd-dddd-4ddd-8ddd-dddddddddddd",
              kind: "reply",
              author: { kind: "session", id: "ses-5" },
              first_line: "Taking it now.",
              created_at: ago(now, 45_000),
            },
          },
        ],
        now
      ),
    };

    // The command dates each age by its own clock when it prints, after its four reads: the clock
    // stands at `now` until then, so each age is the one written above, however long they take.
    setSystemTime(new Date(now));
    const { code, stdout, stderr } = await runInbox().finally(() => setSystemTime());

    expect(stderr).toBe("");
    expect(code).toBe(0);
    // A thread on a document is named by its slug, an agent thread by the session's name, and a
    // reply written in the last minute reads `<1m`.
    expect(stdout).toContain(
      [
        "Unread threads 2",
        "- design-notes · message · Is the nightly export still ours? · user bob@example.com · 2d · /projects/CORE/documents/design-notes",
        "- legion-implementer · agent · Can you take the migration next? · session ses-5 · <1m · /agents/ses-5/live",
      ].join("\n")
    );
  });

  test("a thread whose root its author deleted prints the deleted line where its subject was", async () => {
    const now = Date.now();
    // A comment thread whose root its author deleted, then the default rows: the delete cleared
    // the root's body, which the subject is read from.
    const rows = threadRows(now);
    unreadAnswer = {
      status: 200,
      body: unreadBody(
        [
          {
            ...rows[0],
            thread_id: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee",
            ref: "/issues/DSP-6/comments/eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee",
            subject: "",
            deleted_at: "2026-11-02T08:00:00Z",
            deleted_by: { kind: "user", id: "alice@example.com" },
          },
          ...rows,
        ],
        now
      ),
    };

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    // The deleted line stands where the root's subject was; the thread's author and age are the
    // fixture's, which this row does not read.
    expect(
      threadLine(stdout, "/issues/DSP-6/comments/eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee")
    ).toStartWith(
      "- DSP-6 · comment · Deleted by user alice@example.com at 2026-11-02T08:00:00Z · "
    );
    expect(
      threadLine(stdout, "/issues/DSP-6/comments/66666666-6666-4666-8666-666666666666")
    ).toStartWith("- DSP-6 · comment · The staging box lost its disk again · ");
  });

  test("a thread whose root its author edited prints the edited mark after its subject", async () => {
    const now = Date.now();
    // The subject is the head of the root's words as they stand, which an edit replaced: the line
    // says the root was edited and when, beside them. The default rows carry no edit and no mark.
    const rows = threadRows(now);
    unreadAnswer = {
      status: 200,
      body: unreadBody(
        [
          {
            ...rows[0],
            thread_id: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee",
            ref: "/issues/DSP-6/comments/eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee",
            subject: "The staging box is back",
            edited_at: "2026-11-02T08:00:00Z",
          },
          ...rows,
        ],
        now
      ),
    };

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    // The edited mark follows the root's subject, and a root nobody edited carries none; the
    // thread's author and age are the fixture's, which this row does not read.
    expect(
      threadLine(stdout, "/issues/DSP-6/comments/eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee")
    ).toStartWith("- DSP-6 · comment · The staging box is back · edited 2026-11-02T08:00:00Z · ");
    const standing = threadLine(
      stdout,
      "/issues/DSP-6/comments/66666666-6666-4666-8666-666666666666"
    );
    expect(standing).toStartWith("- DSP-6 · comment · The staging box lost its disk again · ");
    expect(standing).not.toContain("edited");
  });

  test("counts the unread threads in the call's details", async () => {
    const { code } = await runInbox();

    expect(code).toBe(0);
    // The counts are not printed; the command leaves them in the session's ledger line.
    const ledger = readFileSync(
      join(stateDir, "sessions", "ses-1", "results.jsonl"),
      "utf-8"
    ).trim();
    const entry = JSON.parse(ledger) as { details?: Record<string, unknown> };
    // Every credential request the broker lists, the expired one included.
    expect(entry.details).toMatchObject({ asks: 5, unread_threads: 2, credential_requests: 3 });
  });

  test("a failed read of the unread threads warns on stderr, counts no threads and prints the rest", async () => {
    unreadAnswer = refusal("INTERNAL", "the thread list could not be read", 502);

    const { code, stdout, stderr } = await runInbox();

    expect(code).toBe(0);
    expect(stderr).toBe(
      "dispatch: warning: unread threads could not be read: INTERNAL the thread list could not be read\n"
    );
    expect(stdout).toContain("Unread threads 0\n");
    // The asks and the credential requests are read apart from the threads, and still print.
    expect(stdout).toContain("Needs you 4\n");
    expect(stdout).toContain("Later 1\n");
    expect(stdout.trimEnd().endsWith(EXPIRED_LINE)).toBe(true);
  });

  test("a scope refusal from the read of the unread threads exits 1 naming the code and the scope", async () => {
    unreadAnswer = SCOPE_REFUSED;

    const { code, stdout } = await runInbox();

    expect(code).toBe(1);
    expect(stdout).toContain("OAUTH_SCOPE_REQUIRED");
    expect(stdout).toContain("does not hold the person scope");
    expect(stdout).not.toContain("Needs you");
  });
});
