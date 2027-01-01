import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

const makeDirectory = temporaryDirectories("dispatch-resolved-priority");

const TOKEN = fixtureSecret("dsp");

const AT = "2026-11-27T00:00:00Z";
const ASSIGNEE = "bob@example.com";

interface Priorities {
  readonly priority: number | null;
  readonly resolved_priority?: number | null;
  readonly priority_from?: string | null;
}

interface StubIssue extends Priorities {
  readonly title: string;
  readonly status: string;
  readonly parent: string | null;
}

const ISSUES: Record<string, StubIssue> = {
  "ACME-1": {
    title: "Import every project",
    status: "in_progress",
    parent: null,
    priority: 0,
    resolved_priority: 0,
    priority_from: null,
  },
  "ACME-2": {
    title: "Wire the importer",
    status: "todo",
    parent: "ACME-1",
    priority: null,
    resolved_priority: 0,
    priority_from: "ACME-1",
  },
  "ACME-3": {
    title: "Ship the parser",
    status: "todo",
    parent: null,
    priority: 2,
    resolved_priority: 2,
    priority_from: null,
  },
  "ACME-4": {
    title: "Tidy the docs",
    status: "backlog",
    parent: null,
    priority: null,
    resolved_priority: null,
    priority_from: null,
  },
  "ACME-5": { title: "Read from an older server", status: "todo", parent: null, priority: 1 },
};

const LISTED = ["ACME-1", "ACME-2", "ACME-3", "ACME-4"];

function prioritiesOf(key: string): Priorities {
  const { priority, resolved_priority, priority_from } = ISSUES[key] ?? { priority: null };
  return {
    priority,
    ...(resolved_priority === undefined ? {} : { resolved_priority }),
    ...(priority_from === undefined ? {} : { priority_from }),
  };
}

function issueBody(key: string) {
  const issue = ISSUES[key];
  return {
    key,
    project: "ACME",
    title: issue?.title,
    status: issue?.status,
    ...prioritiesOf(key),
    assignee: ASSIGNEE,
    claim: null,
    labels: [],
    components: { mode: "inherit", ids: [], inherited_from: null, unknown: [] },
    route: null,
    parent: issue?.parent ?? null,
    blocked_by: [],
    external_links: [],
    artifacts: [],
    open_asks: [],
    repo: null,
    resolved_repo: null,
    ...(issue?.resolved_priority === undefined ? {} : { due_date: null }),
    last_seq: 0,
    advances: [],
    advances_revision: 0,
  };
}

function summaryRow(key: string) {
  const issue = ISSUES[key];
  return {
    key,
    title: issue?.title,
    status: issue?.status,
    ...prioritiesOf(key),
    parent: issue?.parent ?? null,
    labels: [],
    open_asks: 0,
    claim: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    updated_at: AT,
    progress: { tasks: null, children: null },
  };
}

const CHILD_ASK = "11111111-1111-4111-8111-111111111111";
const OWN_ASK = "22222222-2222-4222-8222-222222222222";
const CHILD_QUESTION = "Which importer do we keep?";
const OWN_QUESTION = "Ship the parser before the importer?";

function openAsk(id: string, key: string, question: string) {
  return {
    id,
    issue_key: key,
    ref: `/issues/${key}/asks/${id}`,
    kind: "question",
    urgency: "med",
    question,
    created_at: AT,
    age_seconds: 3600,
    ...prioritiesOf(key),
    owner: { issue: { key, title: ISSUES[key]?.title } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
    waiting_on_person: ASSIGNEE,
  };
}

function inboxRow(id: string, key: string, question: string) {
  return {
    id,
    author: { kind: "session", id: "ses-9" },
    kind: "question",
    options: [],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    opened_event_id: 1,
    created_at: AT,
    edited_at: null,
    ...prioritiesOf(key),
    snoozed_until: null,
    thread: { replies: [], edits: [], answers: [], followers: [] },
    issue_key: key,
    issue: { key, title: ISSUES[key]?.title, assignee: ASSIGNEE },
    question,
    waiting_on: "human",
  };
}

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const { pathname, searchParams } = new URL(request.url);
    if (request.method !== "GET") {
      return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
    }
    if (pathname === "/api/v1/issues") {
      const rows = LISTED.map(summaryRow);
      if (!searchParams.has("limit")) return Response.json(rows);
      return Response.json({
        issues: rows,
        total: rows.length,
        limit: Number(searchParams.get("limit")),
        offset: Number(searchParams.get("offset")),
      });
    }
    const issue = pathname.match(/^\/api\/(v[12])\/issues\/(ACME-\d+)(\/[a-z]+)?$/);
    if (issue !== null && issue[2] !== undefined && issue[2] in ISSUES) {
      const [, version, key = "", part = ""] = issue;
      if (version === "v2" && part === "") return Response.json(issueBody(key));
      if (part === "/events") return Response.json([]);
      if (part === "/coverage") return Response.json({ gaps: [] });
      if (part === "/references") {
        return Response.json({ node: { kind: "issue", id: key }, edges: [], members: [] });
      }
    }
    if (pathname === "/api/v1/references") {
      return Response.json({ node: { kind: "issue", id: "ACME-1" }, edges: [], members: [] });
    }
    if (pathname === "/api/v1/asks/open") {
      return Response.json({
        session_id: "ses-1",
        as_of: AT,
        opened_since: false,
        count: 2,
        waiting_on_human: 2,
        waiting_on_agent: 0,
        asks: [
          openAsk(CHILD_ASK, "ACME-2", CHILD_QUESTION),
          openAsk(OWN_ASK, "ACME-3", OWN_QUESTION),
        ],
      });
    }
    if (pathname === "/api/v1/whoami") {
      return Response.json({ kind: "agent", owner: ASSIGNEE, service: null, scopes: ["person"] });
    }
    if (pathname === "/api/v2/me/inbox") {
      const items = [
        inboxRow(CHILD_ASK, "ACME-2", CHILD_QUESTION),
        inboxRow(OWN_ASK, "ACME-3", OWN_QUESTION),
      ].map((ask) => ({ kind: "ask", type: "question", at: AT, ask }));
      return Response.json({
        items,
        counts: {
          asks_waiting: items.length,
          threads_unread: 0,
          needs_you: items.length,
          by_type: {},
        },
        total: items.length,
      });
    }
    if (pathname === "/api/v2/credential-requests")
      return Response.json({ items: [], total: 0, limit: 200, offset: 0 });
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  },
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  stateDir = makeDirectory();
  resetAdviceMemory();
});

async function run(argv: readonly string[]): Promise<{
  code: number;
  stdout: string;
  stderr: string;
}> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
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

describe("the command prints the priority an issue takes, and where it comes from", () => {
  test("dispatch read prints an inherited priority with its issue, an own one alone, and none for none", async () => {
    for (const [key, reading, line] of [
      ["ACME-2", "a P0 it takes from ACME-1", "Priority level: P0 (from ACME-1)"],
      ["ACME-3", "a P2 of its own", "Priority level: P2"],
      ["ACME-4", "no priority on its chain", undefined],
      ["ACME-5", "an older Dispatch's own P1, with no resolved_priority", "Priority level: P1"],
    ] as const) {
      const { code, stdout, stderr } = await run(["read", "--issue", key]);

      expect(code, `${key}: ${stderr}${stdout}`).toBe(0);
      const printed = stdout.split("\n").filter((text) => text.startsWith("Priority level:"));
      expect(
        printed,
        `the priority level line dispatch read prints for ${key}, ${reading}`
      ).toEqual(line === undefined ? [] : [line]);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch issues prints each row's resolved priority and, where it is inherited, its issue", async () => {
    const { code, stdout, stderr } = await run(["issues", "--project", "ACME"]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout.trimEnd().split("\n")).toEqual([
      "4 issues in ACME",
      "ACME-1 [in_progress] P0 Import every project",
      "ACME-2 [todo] P0 (from ACME-1) Wire the importer · child of ACME-1",
      "ACME-3 [todo] P2 Ship the parser",
      "ACME-4 [backlog] Tidy the docs",
    ]);
  });

  test("dispatch issues --json carries each row's resolved priority and its issue beside its own priority", async () => {
    const { code, stdout } = await run(["issues", "--project", "ACME", "--json"]);

    expect(code).toBe(0);
    const printed = JSON.parse(stdout) as { readonly issues: readonly Record<string, unknown>[] };
    expect(
      printed.issues.map((row) => ({
        key: row["key"],
        priority: row["priority"],
        resolved_priority: row["resolved_priority"],
        priority_from: row["priority_from"],
      })),
      "each JSON row's own priority, resolved priority and the issue it comes from"
    ).toEqual([
      { key: "ACME-1", priority: 0, resolved_priority: 0, priority_from: null },
      { key: "ACME-2", priority: null, resolved_priority: 0, priority_from: "ACME-1" },
      { key: "ACME-3", priority: 2, resolved_priority: 2, priority_from: null },
      { key: "ACME-4", priority: null, resolved_priority: null, priority_from: null },
    ]);
  });

  test("dispatch open-asks prints the same words on an ask of an issue that inherits its priority", async () => {
    const { code, stdout, stderr } = await run(["open-asks"]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    const lines = stdout.split("\n");
    expect(
      lines.find((line) => line.includes(CHILD_QUESTION)),
      "the open ask on ACME-2, which takes P0 from ACME-1"
    ).toStartWith(
      `- 1h · P0 (from ACME-1) · ACME-2: Wire the importer · asked of ${ASSIGNEE} · ${CHILD_QUESTION} · `
    );
    expect(
      lines.find((line) => line.includes(OWN_QUESTION)),
      "the open ask on ACME-3, which holds its own P2"
    ).toStartWith(
      `- 1h · P2 · ACME-3: Ship the parser · asked of ${ASSIGNEE} · ${OWN_QUESTION} · `
    );
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch inbox prints the same words on an ask of an issue that inherits its priority", async () => {
    const { code, stdout, stderr } = await run(["inbox"]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    const lines = stdout.split("\n");
    expect(
      lines.find((line) => line.includes(CHILD_QUESTION)),
      "the Inbox row of the ask on ACME-2, which takes P0 from ACME-1"
    ).toBe(
      `- ACME-2 · P0 (from ACME-1) · question · ${CHILD_QUESTION} · dispatch://ACME-2/ask/${CHILD_ASK}`
    );
    expect(
      lines.find((line) => line.includes(OWN_QUESTION)),
      "the Inbox row of the ask on ACME-3, which holds its own P2"
    ).toBe(`- ACME-3 · P2 · question · ${OWN_QUESTION} · dispatch://ACME-3/ask/${OWN_ASK}`);
  });
});
