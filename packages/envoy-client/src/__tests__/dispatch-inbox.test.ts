import { afterAll, afterEach, beforeEach, describe, expect, setSystemTime, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { pageOf } from "../../test/page-answer";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-inbox");

const TOKEN = fixtureSecret("dsp");

const VIEWER = "alice@example.com";
const SNOOZED_ID = "33333333-3333-4333-8333-333333333333";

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

const EXPIRED_LINE =
  "- agent_secret · stripe/key · 2026-11-01T08:00:00Z · expired 2026-11-01T08:30:00Z · session request=ses-7, enrollment=-";

function ago(now: number, ms: number): string {
  return new Date(now - ms).toISOString();
}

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

function repliesBody(rows: Record<string, unknown>[], now: number): Record<string, unknown> {
  return { rows, total: rows.length, limit: 0, offset: 0, as_of: new Date(now).toISOString() };
}

function meInboxBody(
  asks: readonly Record<string, unknown>[],
  threads: readonly Record<string, unknown>[]
): Record<string, unknown> {
  const items = [
    ...asks.map((ask) => ({ kind: "ask", type: ask["kind"], at: ask["created_at"], ask })),
    ...threads.map((thread) => ({
      kind: "thread",
      type: "thread",
      at: replyTime(thread),
      thread,
    })),
  ];
  return {
    items,
    counts: {
      asks_waiting: asks.length,
      threads_unread: threads.length,
      needs_you: items.length,
      by_type: {},
    },
    total: items.length,
  };
}

function replyTime(thread: Record<string, unknown>): string {
  const reply = thread["reply"];
  return reply !== null &&
    typeof reply === "object" &&
    "created_at" in reply &&
    typeof reply.created_at === "string"
    ? reply.created_at
    : "";
}

function threadLine(stdout: string, ref: string): string | undefined {
  return stdout.split("\n").find((line) => line.startsWith("- ") && line.endsWith(` · ${ref}`));
}

type Refused = { readonly status: number; readonly body: unknown };
type Answer = typeof LISTED | Refused;

const LISTED = "listed" as const;
let whoamiAnswer: Answer = LISTED;
let inboxAnswer: Answer = LISTED;
let pendingAnswer: Refused | readonly Record<string, unknown>[] = PENDING;
let pendingPages: Readonly<Record<string, readonly Record<string, unknown>[]>> = {};
let repliesAnswer: Answer = LISTED;
const requests: string[] = [];

function refusal(code: string, error: string, status: number): Refused {
  return { status, body: { code, error } };
}

const SCOPE_REFUSED = refusal(
  "OAUTH_SCOPE_REQUIRED",
  "this request's credential does not hold the person scope, which this route requires",
  403
);

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const url = new URL(request.url);
    const { pathname, search } = url;
    requests.push(`${request.method} ${pathname}${search}`);
    const answered = (answer: Answer, listed: unknown): Response =>
      answer === LISTED
        ? Response.json(listed)
        : Response.json(answer.body, { status: answer.status });
    if (pathname === "/api/v2/me") {
      return answered(whoamiAnswer, {
        ...WHOAMI_NO_CUT,
        person: VIEWER,
      });
    }
    if (pathname === "/api/v2/me/inbox") {
      const now = Date.now();
      for (const answer of [inboxAnswer, repliesAnswer]) {
        if (answer !== LISTED && answer.status !== 200) {
          return Response.json(answer.body, { status: answer.status });
        }
      }
      const asks = (inboxAnswer === LISTED ? ROWS : inboxAnswer.body) as Record<string, unknown>[];
      const replies = (
        repliesAnswer === LISTED ? repliesBody(threadRows(now), now) : repliesAnswer.body
      ) as {
        rows: Record<string, unknown>[];
      };
      return Response.json(meInboxBody(asks, replies.rows));
    }
    if (pathname === "/api/v2/me/credential-requests") {
      if ("status" in pendingAnswer)
        return Response.json(pendingAnswer.body, { status: pendingAnswer.status });
      const tokens = Object.keys(pendingPages);
      const token = url.searchParams.get("page_token");
      const following = tokens[token === null ? 0 : tokens.indexOf(token) + 1];
      const next = `${url.origin}${pathname}?limit=200&page_token=${following}`;
      return Response.json({
        items: token === null ? pendingAnswer : pendingPages[token],
        total: null,
        next: following === undefined ? null : next,
      });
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
  pendingAnswer = PENDING;
  pendingPages = {};
  repliesAnswer = LISTED;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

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
  // If this test fails because it is brittle, delete it.
  test("prints the counts, the headings in order and each row's fields", async () => {
    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout.trimEnd().split("\n")).toEqual([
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
      "Credential requests 3",
      "- agent_secret · github/token, aws/role · 2026-11-02T09:00:00Z · session request=ses-7, enrollment=ses-8 · https://broker.example.com/approve/rec-1",
      "- launcher_credential · runner-12 · 2026-11-02T10:00:00Z",
      EXPIRED_LINE,
    ]);
    expect(requests.sort()).toEqual([
      "GET /api/v2/me",
      "GET /api/v2/me/credential-requests?limit=200",
      "GET /api/v2/me/inbox?state=unread",
    ]);
  });

  test("every page of the credential requests is read, also after a page without one", async () => {
    pendingAnswer = PENDING.slice(0, 1);
    pendingPages = { second: [], third: PENDING.slice(1) };

    const { code, stdout } = await runInbox();

    expect(code).toBe(0);
    expect(stdout).toContain("Credential requests 3\n- agent_secret · github/token, aws/role");
    expect(stdout).toContain(EXPIRED_LINE);
    expect(requests.filter((asked) => asked.includes("credential-requests"))).toEqual([
      "GET /api/v2/me/credential-requests?limit=200",
      "GET /api/v2/me/credential-requests?limit=200&page_token=second",
      "GET /api/v2/me/credential-requests?limit=200&page_token=third",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a failed credential-request read warns on stderr, counts none and prints the rest", async () => {
    pendingAnswer = refusal("BROKER_UNAVAILABLE", "the secrets broker did not answer", 502);

    const { code, stdout, stderr } = await runInbox();

    expect(code).toBe(0);
    expect(stderr).toBe(
      "dispatch: warning: credential requests could not be read: BROKER_UNAVAILABLE the secrets broker did not answer\n"
    );
    expect(stdout).toContain("Needs you 2\n");
    expect(stdout.trimEnd().endsWith("Credential requests 0")).toBe(true);
    expect(stdout).toContain("Waiting on agents 2\n");
    expect(stdout).toContain("Later 1\n");
  });

  test("a Dispatch with no secrets broker counts 0 requests and gives no warning", async () => {
    pendingAnswer = refusal("FEATURE_OFF", "this Dispatch has no secrets broker", 404);

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("Needs you 2\n");
    expect(stdout.trimEnd().endsWith("Credential requests 0")).toBe(true);
  });

  test("a 404 for another reason than an absent broker gives a warning", async () => {
    pendingAnswer = refusal("NOT_FOUND", "not found", 404);

    const { code, stderr } = await runInbox();

    expect(code).toBe(0);
    expect(stderr).toBe(
      "dispatch: warning: credential requests could not be read: NOT_FOUND not found\n"
    );
  });

  test("lists each of 201 credential requests once, in Dispatch's order", async () => {
    const hosts = Array.from({ length: 201 }, (_, at) => `runner-${1000 - at}`);
    pendingAnswer = hosts.map((host) => ({
      record_id: `rec-${host}`,
      kind: "launcher_credential",
      identifiers: [host],
      requested_at: "2026-11-02T10:00:00Z",
      state: "pending",
    }));

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("Needs you 203\n");
    expect(stdout.trimEnd().split("\n").slice(-202)).toEqual([
      "Credential requests 201",
      ...hosts.map((host) => `- launcher_credential · ${host} · 2026-11-02T10:00:00Z`),
    ]);
  });

  test("an expired request with no deadline is marked expired alone, and Needs you counts none of a list of expired requests", async () => {
    pendingAnswer = [
      {
        record_id: "rec-9",
        kind: "launcher_credential",
        identifiers: ["runner-9"],
        requested_at: "2026-11-01T07:00:00Z",
        state: "expired",
      },
    ];

    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("Needs you 2\n");
    expect(
      stdout
        .trimEnd()
        .endsWith(
          "Credential requests 1\n- launcher_credential · runner-9 · 2026-11-01T07:00:00Z · expired"
        )
    ).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("a Dispatch sign-in's line names it, the scopes it asks for and its reason; a machine login's and a secret request's are unchanged", async () => {
    const noSession = { request: null, enrollment: null };
    pendingAnswer = [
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
    ];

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
      pendingAnswer = PENDING;
      refuse();

      const { code, stdout } = await runInbox();

      expect(code).toBe(1);
      expect(stdout).toContain("OAUTH_SCOPE_REQUIRED");
      expect(stdout).toContain("does not hold the person scope");
      expect(stdout).not.toContain("Needs you");
    }
  });

  // If this test fails because it is brittle, delete it.
  test("lists a Reply row by its owner and an Agent row by its session, with replier and age", async () => {
    const now = Date.now();
    repliesAnswer = {
      status: 200,
      body: repliesBody(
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

    setSystemTime(new Date(now));
    const { code, stdout, stderr } = await runInbox().finally(() => setSystemTime());

    expect(stderr).toBe("");
    expect(code).toBe(0);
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
    const rows = threadRows(now);
    repliesAnswer = {
      status: 200,
      body: repliesBody(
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
    const rows = threadRows(now);
    repliesAnswer = {
      status: 200,
      body: repliesBody(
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
    const ledger = readFileSync(
      join(stateDir, "sessions", "ses-1", "results.jsonl"),
      "utf-8"
    ).trim();
    const entry = JSON.parse(ledger) as { details?: Record<string, unknown> };
    expect(entry.details).toMatchObject({ asks: 5, unread_threads: 2, credential_requests: 3 });
  });

  test("a failed Inbox read exits 1 naming the code and prints no band", async () => {
    repliesAnswer = refusal("INTERNAL", "the Inbox could not be read", 502);

    const { code, stdout } = await runInbox();

    expect(code).toBe(1);
    expect(stdout).toContain("INTERNAL");
    expect(stdout).not.toContain("Needs you");
  });

  test("a scope refusal from the Inbox read exits 1 naming the code and the scope", async () => {
    repliesAnswer = SCOPE_REFUSED;

    const { code, stdout } = await runInbox();

    expect(code).toBe(1);
    expect(stdout).toContain("OAUTH_SCOPE_REQUIRED");
    expect(stdout).toContain("does not hold the person scope");
    expect(stdout).not.toContain("Needs you");
  });
});
