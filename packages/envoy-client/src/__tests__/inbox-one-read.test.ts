import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// `dispatch inbox` reads the person's Inbox in one request, GET /api/v2/me/inbox?state=unread
// with no limit, and prints each entry where the Inbox page bands it. The stub answers that route
// alone beside whoami and the credential list, so a second Inbox read fails the command.

const makeDirectory = temporaryDirectories("inbox-one-read");
const TOKEN = fixtureSecret("dsp");
const VIEWER = "alice@example.com";

/** An ask entry of `type`, waiting on whose turn `waitingOn` names. */
function askEntry(id: string, key: string, type: string, waitingOn: string, question: string) {
  return {
    kind: "ask",
    type,
    at: "2026-12-01T00:00:00Z",
    ask: {
      id,
      author: { kind: "session", id: "ses-9" },
      kind: type === "approval" ? "approval" : "question",
      options: [],
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "open",
      answer: null,
      opened_event_id: 1,
      created_at: "2026-12-01T00:00:00Z",
      edited_at: null,
      priority: null,
      snoozed_until: null,
      issue_key: key,
      issue: { key, title: `Issue ${key}`, assignee: VIEWER },
      question,
      waiting_on: waitingOn,
      thread: { replies: [], edits: [], answers: [], followers: [] },
    },
  };
}

/** A thread entry: a comment thread the person was mentioned in, newest reply a minute and a
 *  half old. */
function mentionEntry(now: number) {
  const at = new Date(now - 90_000).toISOString();
  return {
    kind: "thread",
    type: "thread",
    at,
    thread: {
      kind: "comment",
      thread_id: "66666666-6666-4666-8666-666666666666",
      ref: "/issues/DSP-6/comments/66666666-6666-4666-8666-666666666666",
      subject: "Alice, can you look at the disk?",
      issue: { key: "DSP-6", title: "Staging" },
      priority: null,
      project: "DSP",
      read_through: new Date(now - 3_600_000).toISOString(),
      unread: true,
      unread_count: 1,
      reply: {
        id: "99999999-9999-4999-8999-999999999999",
        kind: "reply",
        author: { kind: "user", id: "bob@example.com" },
        first_line: "Alice, can you look at the disk?",
        created_at: at,
      },
    },
  };
}

const requests: string[] = [];

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const { pathname, search } = new URL(request.url);
    requests.push(`${request.method} ${pathname}${search}`);
    if (pathname === "/api/v1/whoami") {
      return Response.json({ kind: "agent", owner: VIEWER, service: null, scopes: ["person"] });
    }
    if (pathname === "/api/v1/credential-requests") return Response.json({ pending: [] });
    if (pathname === "/api/v2/me/inbox") {
      const items = [
        mentionEntry(Date.now()),
        askEntry(
          "11111111-1111-4111-8111-111111111111",
          "DSP-1",
          "question",
          "human",
          "Which store?"
        ),
        askEntry(
          "22222222-2222-4222-8222-222222222222",
          "DSP-2",
          "decision",
          "human",
          "Keep the cache?"
        ),
        askEntry(
          "33333333-3333-4333-8333-333333333333",
          "DSP-3",
          "approval",
          "agent",
          "Approve spec.md?"
        ),
      ];
      return Response.json({
        items,
        counts: { asks_waiting: 2, threads_unread: 1, needs_you: 3, by_type: {} },
        total: items.length,
      });
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  },
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  stateDir = makeDirectory();
  resetAdviceMemory();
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

describe("dispatch inbox reads the one Inbox read", () => {
  test("sends one read with state=unread and no limit, and prints each entry in its band", async () => {
    const { code, stdout, stderr } = await runInbox();

    expect(stderr).toBe("");
    expect(code).toBe(0);
    const inboxReads = requests.filter(
      (line) => line.includes("/inbox") || line.includes("/me/replies")
    );
    expect(inboxReads).toEqual(["GET /api/v2/me/inbox?state=unread"]);
    expect(stdout.trimEnd().split("\n")).toEqual([
      "Needs you 2",
      "- DSP-1 · P- · question · Which store? · dispatch://DSP-1/ask/11111111-1111-4111-8111-111111111111",
      "- DSP-2 · P- · question · Keep the cache? · dispatch://DSP-2/ask/22222222-2222-4222-8222-222222222222",
      "",
      "Waiting on agents 1",
      "- DSP-3 · P- · approval · Approve spec.md? · dispatch://DSP-3/ask/33333333-3333-4333-8333-333333333333",
      "",
      "Later 0",
      "",
      "Unread threads 1",
      "- DSP-6 · comment · Alice, can you look at the disk? · user bob@example.com · 1m · /issues/DSP-6/comments/66666666-6666-4666-8666-666666666666",
      "",
      "Credential requests 0",
    ]);
  });
});
