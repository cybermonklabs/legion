import { afterAll, beforeEach, describe, expect, jest, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
  overCapMessage,
  type StatusChangeEntry,
} from "@legion/contracts";
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { onlyAsked } from "../../test/issue-answers";
import { keyedLayer } from "../../test/keyed-layer";
import { problemAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { executeDispatchTool, resetAdviceMemory } from "../dispatch-execute";
import { DispatchServiceError } from "../dispatch-http";
import { messageFor } from "../errors";
import { ToolInputError } from "../tool-input-errors";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly search: string;
  readonly body: unknown;
  readonly key: string | null;
}

interface Answer {
  readonly status: number;
  readonly body: Record<string, unknown>;
}

const FIXTURES = join(
  import.meta.dir,
  "..",
  "..",
  "..",
  "envoy",
  "internal",
  "dispatch",
  "api",
  "testdata",
  "status-change"
);

function fixture(name: string): Answer {
  return JSON.parse(readFileSync(join(FIXTURES, `${name}.json`), "utf-8")) as Answer;
}

const changed = fixture("changed");
const dryRun = fixture("dry-run");
const conflict = fixture("conflict");
const conflictMidway = fixture("conflict-midway");

function errorOf(answer: Answer): string {
  const { error } = answer.body;
  if (typeof error !== "string") throw new Error("the fixture's answer carries no error text");
  return error;
}

function movedTo(answer: Answer, status: string): Answer {
  const issue = answer.body["issue"] as Record<string, unknown>;
  const entries = answer.body["changed"] as StatusChangeEntry[];
  return {
    status: answer.status,
    body: {
      ...answer.body,
      issue: { ...issue, status },
      changed: entries.map((entry) => ({ ...entry, issue: { ...entry.issue, status }, status })),
    },
  };
}

function closed(answer: Answer, keys?: readonly string[]): Answer {
  const { status, body } = movedTo(answer, "done");
  const entries = body["changed"] as StatusChangeEntry[];
  return {
    status,
    body: {
      ...body,
      issue: { ...(body["issue"] as Record<string, unknown>), last_seq: 9 },
      changed: entries.filter((entry) => keys === undefined || keys.includes(entry.key)),
    },
  };
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("dispatch-status-rule");
const TOKEN = fixtureSecret("dsp");
const AT = "2026-01-01T00:00:01Z";
const REASON_ID = "00000000-0000-4000-8000-0000000000aa";
const COMMENT_ID = "00000000-0000-4000-8000-0000000000bb";

interface Row {
  readonly key: string;
  readonly title: string;
  readonly status: string;
  readonly parent: string | null;
  readonly labels?: readonly string[];
}

const ACME: readonly Row[] = [
  {
    key: "ACME-1",
    title: "Epic on the backlog",
    status: "backlog",
    parent: null,
    labels: ["epic"],
  },
  { key: "ACME-2", title: "Issue started with its epic", status: "backlog", parent: "ACME-1" },
  { key: "ACME-3", title: "Child unlinked from the issue", status: "backlog", parent: "ACME-2" },
  { key: "ACME-4", title: "Parent closed with its tree", status: "in_progress", parent: null },
  { key: "ACME-5", title: "Child in work", status: "todo", parent: "ACME-4" },
  { key: "ACME-6", title: "Grandchild in work", status: "in_progress", parent: "ACME-5" },
  { key: "ACME-7", title: "Parent closed with its children", status: "in_progress", parent: null },
  { key: "ACME-8", title: "First child closed", status: "todo", parent: "ACME-7" },
  { key: "ACME-9", title: "Second child", status: "todo", parent: "ACME-7" },
  { key: "ACME-10", title: "Filed between two steps", status: "triage", parent: "ACME-9" },
];

function summary(row: Row) {
  return {
    key: row.key,
    title: row.title,
    status: row.status,
    priority: null,
    parent: row.parent,
    labels: row.labels ?? [],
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

function details(row: Row) {
  const template = changed.body["issue"] as Record<string, unknown>;
  return {
    ...template,
    key: row.key,
    number: Number(row.key.split("-")[1]),
    title: row.title,
    status: row.status,
    parent: row.parent,
    labels: row.labels ?? [],
    artifacts: [],
    open_asks: [],
    children: ACME.filter((child) => child.parent === row.key).map((child) => ({
      key: child.key,
      title: child.title,
      status: child.status,
      active_at: AT,
      blockers: [],
      external_links: [],
      subtree_done: 0,
      subtree_total: 0,
    })),
  };
}

let listing: readonly Row[] = ACME;
let statusChange: Answer | "no route" = changed;
let statusDryRun: Answer = dryRun;
let patchAnswer: Answer | undefined;
let closeAnswer: Answer | "no route" | "lost" = closed(dryRun, ["ACME-4"]);
let createAnswer: Answer | undefined;

const systemComment = {
  id: COMMENT_ID,
  issue_key: "ACME-3",
  artifact_id: null,
  author: { kind: "system", id: "parent-status-rule" },
  body: "Dispatch removed this issue from ACME-2, because alice's status change of ACME-2 passed `unlink_children`. Dispatch keeps a parent's status in line with its children's: a closed issue has no open issue below it.",
  anchor: null,
  resolved: false,
  reply_to: null,
  created_at: AT,
  updated_at: AT,
};

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(
    async (request: Request) => {
      const { pathname, search, searchParams } = new URL(request.url);
      if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
      const text = await request.text();
      const body = text === "" ? undefined : JSON.parse(text);
      requests.push({
        method: request.method,
        path: pathname,
        search,
        body,
        key: request.headers.get("Idempotency-Key"),
      });
      const answer = (sent: Answer): Response =>
        sent.status >= 400
          ? problemAnswer(sent.status, { code: "", error: "", ...sent.body })
          : Response.json(sent.body, { status: sent.status });
      if (pathname === "/api/v1/issues" && request.method === "GET") {
        const rows = listing.map(summary);
        if (!searchParams.has("limit")) return Response.json(rows);
        return Response.json({
          issues: rows,
          total: rows.length,
          limit: Number(searchParams.get("limit")),
          offset: Number(searchParams.get("offset")),
        });
      }
      if (
        pathname === "/api/v2/issues" &&
        request.method === "POST" &&
        createAnswer !== undefined
      ) {
        return answer(createAnswer);
      }
      const issue = ACME.find((row) => pathname === `/api/v2/issues/${row.key}`);
      if (issue !== undefined && request.method === "PATCH") {
        const { include_children, unlink_children, dry_run } = body;
        if (![include_children, unlink_children, dry_run].includes(true)) {
          return patchAnswer === undefined ? Response.json(details(issue)) : answer(patchAnswer);
        }
        if (statusChange === "no route") {
          return problemAnswer(404, { code: "NO_ROUTE", error: `no route for PATCH ${pathname}` });
        }
        return answer(dry_run === true ? statusDryRun : statusChange);
      }
      const closing = ACME.find((row) => pathname === `/api/v2/issues/${row.key}/state`);
      if (closing !== undefined && request.method === "PUT") {
        if (closeAnswer === "no route") {
          return problemAnswer(404, { code: "NO_ROUTE", error: `no route for PUT ${pathname}` });
        }
        if (closeAnswer === "lost") {
          return new Response("<html>502 Bad Gateway</html>", {
            status: 502,
            headers: { "Content-Type": "text/html" },
          });
        }
        return answer(closeAnswer);
      }
      const logged = ACME.find((row) => pathname === `/api/v1/issues/${row.key}/events`);
      if (logged !== undefined && request.method === "GET") {
        const comment = (seq: number, id: string, author: Record<string, unknown>) => ({
          id: seq,
          issue_key: logged.key,
          seq,
          type: "comment.created",
          actor: author,
          notify: false,
          created_at: AT,
          payload: { id, issue_key: logged.key, author, body: "x" },
        });
        return Response.json([
          comment(7, COMMENT_ID, { kind: "system", id: "parent-status-rule" }),
          comment(8, REASON_ID, { kind: "session", id: "ses-1" }),
        ]);
      }
      if (issue !== undefined && request.method === "GET") {
        return Response.json(
          onlyAsked(details(issue), ["artifacts", "children", "open_asks"], searchParams)
        );
      }
      if (pathname === `/api/v1/comments/${COMMENT_ID}`) {
        return Response.json({ comment: systemComment, replies: [] });
      }
      if (pathname === "/api/v2/references") {
        return Response.json({ node: { kind: "comment", id: COMMENT_ID }, items: [], total: 0 });
      }
      return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
    },
    { judged: (response) => response.status !== 404 && response.status !== 500 }
  ),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  listing = ACME;
  statusChange = changed;
  statusDryRun = dryRun;
  patchAnswer = undefined;
  closeAnswer = closed(dryRun, ["ACME-4"]);
  createAnswer = undefined;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

const omp = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-1" };

async function run(
  argv: readonly string[],
  host: Record<string, string> = omp,
  fetchImpl?: typeof fetch
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      ...host,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      ...(fetchImpl === undefined ? {} : { fetchImpl }),
    }
  );
  return { code, stdout, stderr };
}

async function runOnRetryClock(argv: readonly string[]) {
  const fetchImpl = (async (input, init) => server.fetch(new Request(input, init))) as typeof fetch;
  jest.useFakeTimers();
  try {
    let finished = false;
    const result = run(argv, omp, fetchImpl).finally(() => {
      finished = true;
    });
    await turnsUntil("the close to finish its retries", () => finished, {
      each: () => jest.advanceTimersByTime(25),
    });
    return await result;
  } finally {
    jest.useRealTimers();
  }
}

function sent(method: string, path: string): Recorded {
  const matching = requests.filter((request) => request.method === method && request.path === path);
  expect(
    matching.map((request) => request.search),
    `${method} ${path}`
  ).toHaveLength(1);
  return matching[0] as Recorded;
}

function requestOrder(): string[] {
  return requests.map(({ method, path, body }) => {
    const dryRun = (body as { readonly dry_run?: unknown } | undefined)?.dry_run === true;
    return `${method} ${path}${dryRun ? " as a dry run" : ""}`;
  });
}

describe("dispatch issue-update closes with a reason", () => {
  const issuePath = "/api/v2/issues/ACME-4";
  const statePath = `${issuePath}/state`;
  const fieldsPatch = `PATCH ${issuePath}`;
  const closePreview = `${fieldsPatch} as a dry run`;
  const closeWrite = `PUT ${statePath}`;
  const closeEvents = "GET /api/v1/issues/ACME-4/events";
  const close = ["issue-update", "--issue", "ACME-4", "--status", "done", "--reason", "Shipped."];
  const link = "https://github.com/acme/worker/pull/42";
  const closeWithFields = [...close, "--title", "Renamed", "--external-link", link];
  const closeWithFieldsFor = (reason: string) =>
    closeWithFields.map((argument) => (argument === "Shipped." ? reason : argument));
  const fieldsWritten = `this call's other changes are already written (title "Renamed"; linked ${link} (1 link))`;
  const fieldsAnswer: Answer = {
    status: 200,
    body: {
      ...details(ACME.find((row) => row.key === "ACME-4") as Row),
      title: "Renamed",
      external_links: [{ url: link }],
      write_recipients: {
        known: true,
        items: [{ kind: "session", id: "ses-9", state: "routed" }],
        event_ids: [7],
      },
    },
  };

  function capitalized(text: string): string {
    return `${text.charAt(0).toUpperCase()}${text.slice(1)}`;
  }

  test.each([
    [409, "ISSUE_CHECKS_NOT_PASSING"],
    [503, "ISSUE_CHECKS_UNREADABLE"],
  ] as const)("a close the dry run refuses with %i %s writes nothing", async (status, refusal) => {
    const message = `Dispatch could not clear the release check (${status}).`;
    statusDryRun = { status, body: { code: refusal, error: message } };

    const { code, stdout } = await (status === 503
      ? runOnRetryClock(closeWithFields)
      : run(closeWithFields));

    expect(requestOrder()[0]).toBe(`GET ${issuePath}`);
    const preflights = requests.slice(1);
    expect(preflights.length).toBeGreaterThan(0);
    for (const request of preflights) {
      expect(request).toMatchObject({
        method: "PATCH",
        path: issuePath,
        body: { dry_run: true, status: "done" },
      });
    }
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`${refusal}: ${message}`);
    expect(stdout).toContain("the close was not sent and this call stored no reason");
  });

  test("a close whose link change the dry run refuses for its basis writes nothing", async () => {
    const message = "Save your pull request link, repository and parent before closing.";
    statusDryRun = { status: 409, body: { code: "ISSUE_CLOSE_BASIS_CHANGED", error: message } };

    const { code, stdout } = await run([
      ...close,
      "--external-link",
      link,
      "--repo",
      "acme/worker",
      "--clear-parent",
    ]);

    expect(requestOrder()).toEqual([`GET ${issuePath}`, closePreview]);
    expect(requests[1]?.body).toEqual({
      dry_run: true,
      status: "done",
      external_links: [{ url: link }],
      repo: "acme/worker",
      parent: null,
      actor: expect.anything(),
    });
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`ISSUE_CLOSE_BASIS_CHANGED: ${message}`);
    expect(stdout).toContain("the close was not sent and this call stored no reason");
  });

  test.each(["passes", "answers PARENT_STATUS_CONFLICT"] as const)(
    "a plain close whose dry run %s sends the reason with the close in one write",
    async (answer) => {
      if (answer !== "passes") statusDryRun = conflict;

      const { code, stdout } = await run(close);

      expect(requestOrder()).toEqual([`GET ${issuePath}`, closePreview, closeWrite, closeEvents]);
      expect(requests[1]?.body).toEqual({
        dry_run: true,
        status: "done",
        actor: expect.anything(),
      });
      expect(requests[2]?.body).toEqual({
        state: "done",
        reason: "Shipped.",
        actor: expect.anything(),
      });
      expect(code, stdout).toBe(0);
      expect(stdout).toBe(
        `ACME-4: reason posted as comment ${REASON_ID} (dispatch://ACME-4/comment/${REASON_ID}); status in_progress -> done\nRecipients: nobody.\n`
      );
    }
  );

  test("a close beside other changes writes them first, then the close with its reason", async () => {
    patchAnswer = fieldsAnswer;

    const { code, stdout } = await run(closeWithFields);

    expect(code, stdout).toBe(0);
    expect(requestOrder()).toEqual([
      `GET ${issuePath}`,
      closePreview,
      fieldsPatch,
      closeWrite,
      closeEvents,
    ]);
    expect(requests[1]?.body).toMatchObject({ external_links: [{ url: link }] });
    expect(requests[2]?.body).toEqual({
      title: "Renamed",
      external_links: [{ url: link }],
      actor: expect.anything(),
    });
    expect(requests[3]?.body).toEqual({
      state: "done",
      reason: "Shipped.",
      actor: expect.anything(),
    });
    expect(stdout).toBe(
      `ACME-4: reason posted as comment ${REASON_ID} (dispatch://ACME-4/comment/${REASON_ID}); status in_progress -> done; title "Renamed"; linked ${link} (1 link)\nRecipients: session:ses-9 (routed).\n`
    );
  });

  test.each([
    [409, "ISSUE_CHECKS_NOT_PASSING", "The release check failed."],
    [409, "ISSUE_CLOSE_BASIS_CHANGED", "Save your new repository before closing."],
    [503, "ISSUE_CHECKS_UNREADABLE", "Dispatch could not read the release check."],
    [503, "ISSUE_CHECKS_CHANGED", "The inputs to the release check keep changing."],
  ] as const)(
    "a close refused with %i %s after the other changes names them and says that this call stored no reason",
    async (status, refusal, message) => {
      patchAnswer = fieldsAnswer;
      closeAnswer = { status, body: { code: refusal, error: message, changed: [] } };

      const { code, stdout } = await (status === 503
        ? runOnRetryClock(closeWithFields)
        : run(closeWithFields));

      expect(requestOrder().slice(0, 3)).toEqual([`GET ${issuePath}`, closePreview, fieldsPatch]);
      const closes = requests.slice(3);
      if (status === 409) expect(closes).toHaveLength(1);
      else expect(closes.length).toBeGreaterThan(1);
      expect(closes).toEqual(
        closes.map(() => ({
          method: "PUT",
          path: statePath,
          search: "",
          body: { state: "done", reason: "Shipped.", actor: expect.anything() },
          key: closes[0]?.key as string,
        }))
      );
      expect(closes[0]?.key).toBeTruthy();
      expect(code, stdout).toBe(1);
      expect(stdout).toBe(
        `${refusal}: ${message} ${capitalized(fieldsWritten)}; the close did not take effect and this call stored no reason\nRecipients: session:ses-9 (routed).\n`
      );
    }
  );

  test("a close whose answer is lost after the other changes names them and says that the close and its reason may have landed together", async () => {
    patchAnswer = fieldsAnswer;
    closeAnswer = "lost";

    const { code, stdout } = await runOnRetryClock(closeWithFields);

    expect(requestOrder().slice(0, 4)).toEqual([
      `GET ${issuePath}`,
      closePreview,
      fieldsPatch,
      closeWrite,
    ]);
    expect(new Set(requestOrder().slice(3))).toEqual(new Set([closeWrite]));
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(
      `; ${fieldsWritten}; the close and its reason are one write, so ACME-4 has both or neither. Read the issue: if it is not done, this call stored no reason and the close can be sent again`
    );
    expect(stdout).toContain("Recipients: unknown; known recipients: session:ses-9 (routed).");
    expect(stdout).not.toContain("did not take effect");
  });

  test("a close whose write landed with its answer lost names the other changes and says that the close was made", async () => {
    patchAnswer = fieldsAnswer;
    closeAnswer = { status: 409, body: { code: "KEY_COMMITTED", error: "the answer was lost" } };

    const { code, stdout } = await run(closeWithFields);

    expect(requestOrder()).toEqual([`GET ${issuePath}`, closePreview, fieldsPatch, closeWrite]);
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("was made, but its answer was lost on the way back (KEY_COMMITTED)");
    expect(stdout).toContain(
      `${capitalized(fieldsWritten)}; that write holds the close and its reason`
    );
    expect(stdout).toContain("Recipients: unknown; known recipients: session:ses-9 (routed).");
  });

  test("a closing reason over the limit as a whole is refused before anything is read or written", async () => {
    const paragraph = "x".repeat(DISPATCH_EVENT_BODY_MAX / 2);

    const { code, stdout } = await run(closeWithFieldsFor(`${paragraph}\n\n${paragraph}`));

    expect(requestOrder()).toEqual([]);
    expect(code, stdout).toBe(2);
    expect(stdout).toContain(
      `- --reason ${overCapMessage(DISPATCH_EVENT_BODY_MAX + 2, DISPATCH_EVENT_BODY_MAX)}`
    );
  });

  test("a closing reason that fits the limit once its line endings are normalized is sent", async () => {
    const reason = `${"x".repeat(DISPATCH_EVENT_BODY_MAX - 2)}\r\ny`;
    patchAnswer = fieldsAnswer;

    const { code, stdout } = await run(closeWithFieldsFor(reason));

    expect(code, stdout).toBe(0);
    expect(sent("PUT", statePath).body).toMatchObject({ state: "done", reason });
  });

  test("a close whose other changes Dispatch refuses is not sent, and says that nothing is written", async () => {
    patchAnswer = { status: 400, body: { code: "INVALID_TITLE", error: "The title is taken." } };

    const { code, stdout } = await run(closeWithFields);

    expect(requestOrder()).toEqual([`GET ${issuePath}`, closePreview, fieldsPatch]);
    expect(code, stdout).toBe(1);
    expect(stdout).toBe(
      "INVALID_TITLE: The title is taken. Nothing of this call is written: the close was not sent and this call stored no reason\n"
    );
  });

  test("a close whose other changes may have landed is not sent, and says so", async () => {
    for (const [answer, told] of [
      [
        { status: 500, body: { code: "INTERNAL", error: "internal server error" } },
        "this call's other changes may or may not be written, the close was not sent and this call stored no reason",
      ],
      [
        { status: 409, body: { code: "KEY_COMMITTED", error: "the answer was lost" } },
        "that write holds this call's other changes: the close was not sent and this call stored no reason",
      ],
    ] as const) {
      requests.length = 0;
      patchAnswer = answer;

      const { code, stdout } = await runOnRetryClock(closeWithFields);

      expect(new Set(requestOrder())).toEqual(
        new Set([`GET ${issuePath}`, closePreview, fieldsPatch])
      );
      expect(code, stdout).toBe(1);
      expect(stdout.toLowerCase()).toContain(told.toLowerCase());
    }
  });

  test("a close beside other changes whose dry run answers PARENT_STATUS_CONFLICT writes nothing", async () => {
    statusDryRun = conflict;

    const { code, stdout } = await run(closeWithFields);

    expect(requestOrder()).toEqual([`GET ${issuePath}`, closePreview]);
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(
      "The status change's dry run did not pass, so the close was not sent and this call stored no reason"
    );
  });

  test("an include-children close refused after preview changed nothing and stores no reason", async () => {
    const message = "A child's release check failed.";
    closeAnswer = {
      status: 409,
      body: { code: "ISSUE_CHECKS_NOT_PASSING", error: message, changed: [] },
    };

    const { code, stdout } = await run([...close, "--include-children"]);

    expect(requestOrder()).toEqual([
      `GET ${issuePath}`,
      "GET /api/v1/issues",
      closePreview,
      closeWrite,
    ]);
    expect(requests[2]?.body).toMatchObject({
      dry_run: true,
      include_children: true,
      status: "done",
    });
    expect(requests[3]?.body).toEqual({
      state: "done",
      reason: "Shipped.",
      include_children: true,
      actor: expect.anything(),
    });
    expect(code, stdout).toBe(1);
    expect(stdout).toBe(
      `ISSUE_CHECKS_NOT_PASSING: ${message} The close did not take effect and this call stored no reason\n`
    );
  });
});

describe("dispatch issue-update with an option of the status change", () => {
  test("issue-update --include-children sends the status change in one PATCH", async () => {
    statusChange = movedTo(dryRun, "backlog");
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "backlog",
      "--include-children",
    ]);

    expect(code).toBe(0);
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "GET /api/v1/issues",
      "PATCH /api/v2/issues/ACME-4",
    ]);
    expect(sent("GET", "/api/v1/issues").search).toBe("?project=ACME");
    const body = sent("PATCH", "/api/v2/issues/ACME-4").body as Record<string, unknown>;
    expect(Object.keys(body).sort()).toEqual(["actor", "include_children", "status"]);
    expect(body).toMatchObject({ status: "backlog", include_children: true });
    expect(stdout).toBe(
      [
        "ACME-6: status in_progress -> backlog",
        "ACME-5: status todo -> backlog",
        "ACME-4: status in_progress -> backlog",
        "Recipients: nobody.",
        "",
      ].join("\n")
    );
  });

  function statusChanges(key: string): Record<string, unknown>[] {
    return requests
      .filter((request) => request.method === "PATCH" && request.path === `/api/v2/issues/${key}`)
      .map((request) => request.body as Record<string, unknown>);
  }

  const closeTree = [
    "issue-update",
    "--issue",
    "ACME-4",
    "--status",
    "done",
    "--reason",
    "Shipped with its tree.",
    "--include-children",
  ];

  test("--include-children with --status done checks the status change, then closes the issue, the issues under it and its reason in one write", async () => {
    closeAnswer = closed(dryRun);
    const { code, stdout } = await run(closeTree);

    expect(code, stdout).toBe(0);
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "GET /api/v1/issues",
      "PATCH /api/v2/issues/ACME-4 as a dry run",
      "PUT /api/v2/issues/ACME-4/state",
      "GET /api/v1/issues/ACME-4/events",
    ]);
    expect(statusChanges("ACME-4")).toEqual([
      { status: "done", include_children: true, dry_run: true, actor: expect.anything() },
    ]);
    expect(sent("PUT", "/api/v2/issues/ACME-4/state").body).toEqual({
      state: "done",
      reason: "Shipped with its tree.",
      include_children: true,
      actor: expect.anything(),
    });
    expect(stdout).toBe(
      [
        "ACME-6: status in_progress -> done",
        "ACME-5: status todo -> done",
        `ACME-4: reason posted as comment ${REASON_ID} (dispatch://ACME-4/comment/${REASON_ID}); status in_progress -> done`,
        "Recipients: nobody.",
        "",
      ].join("\n")
    );
  });

  test("a close whose dry run Dispatch refuses stores no reason and sends no close", async () => {
    const refusal = {
      code: "BROWSER_SIGN_IN_REQUIRED",
      error:
        "Only a person who is signed in at a browser can close the open issues under an issue together with it (include_children with done). This request presents a token.",
      changed: [],
    };
    statusDryRun = { status: 403, body: refusal };
    const { code, stdout } = await run(closeTree);

    expect(code).toBe(1);
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "GET /api/v1/issues",
      "PATCH /api/v2/issues/ACME-4 as a dry run",
    ]);
    expect(statusChanges("ACME-4")).toEqual([
      { status: "done", include_children: true, dry_run: true, actor: expect.anything() },
    ]);
    expect(stdout).toBe(
      `BROWSER_SIGN_IN_REQUIRED: ${refusal.error} The status change's dry run did not pass, so the close was not sent and this call stored no reason\n`
    );
  });

  test("a close whose dry run answers PARENT_STATUS_CONFLICT still sends the close with its reason", async () => {
    statusDryRun = conflict;
    closeAnswer = closed(dryRun);
    const { code, stdout } = await run(closeTree);

    expect(code, stdout).toBe(0);
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "GET /api/v1/issues",
      "PATCH /api/v2/issues/ACME-4 as a dry run",
      "PUT /api/v2/issues/ACME-4/state",
      "GET /api/v1/issues/ACME-4/events",
    ]);
    expect(stdout).toContain(`ACME-4: reason posted as comment ${REASON_ID}`);
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch artifact with no owner and a name that is not Markdown names both problems before anything is sent", async () => {
    const { code, stdout } = await run(["artifact", "--name", "rows.jsonl", "--content", "c"]);

    expect(code).toBe(2);
    expect(stdout).toContain("issue is required; supply issue or set LEGION_ISSUE");
    expect(stdout).toContain('"rows.jsonl" is not a Markdown name');
    expect(stdout).toStartWith("dispatch artifact was not called: 2 problems\n");
    expect(stdout).not.toContain("Use one of issue or project and give the upload's name.");
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("issue-update with no owner, --status done, --include-children with --unlink-children and no --reason names every problem before anything is sent", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--status",
      "done",
      "--include-children",
      "--unlink-children",
    ]);

    expect(code).toBe(2);
    expect(stdout).toContain("issue is required; supply issue or set LEGION_ISSUE");
    expect(stdout).toContain("status done requires a nonblank reason");
    expect(stdout).toContain("include_children does not go with unlink_children");
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("review with no owner, --verdict changes_requested and no --reason names both problems before anything is sent", async () => {
    const { code, stdout } = await run([
      "review",
      "--artifact",
      "spec.md",
      "--verdict",
      "changes_requested",
      "--version",
      "1",
    ]);

    expect(code).toBe(2);
    expect(stdout).toContain("issue is required; supply issue or set LEGION_ISSUE");
    expect(stdout).toContain(
      "verdict changes_requested requires reason, a non-empty note saying what must change before the document can be approved."
    );
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("suggest with no owner and no --artifact or --ref names both problems before anything is sent", async () => {
    const { code, stdout } = await run(["suggest", "--quote", "a", "--replace-with", "b"]);

    expect(code).toBe(2);
    expect(stdout).toContain("issue is required; supply issue or set LEGION_ISSUE");
    const diagnostic = stdout.split("\n")[2];
    expect(diagnostic).toMatch(/\bartifact\b/);
    expect(diagnostic).toMatch(/\bref\b/);
    expect(requests).toEqual([]);
  });

  test("issue-update --unlink-children sends the status change in one PATCH", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-2",
      "--status",
      "in_progress",
      "--unlink-children",
    ]);

    expect(code).toBe(0);
    expect(requestOrder()).toEqual(["GET /api/v2/issues/ACME-2", "PATCH /api/v2/issues/ACME-2"]);
    const body = sent("PATCH", "/api/v2/issues/ACME-2").body as Record<string, unknown>;
    expect(Object.keys(body).sort()).toEqual(["actor", "status", "unlink_children"]);
    expect(body).toMatchObject({ status: "in_progress", unlink_children: true });
    expect(stdout).toBe(
      [
        "ACME-3: unlinked from ACME-2",
        "ACME-2: status backlog -> in_progress",
        "Recipients: unknown.",
        "",
      ].join("\n")
    );
  });

  test("--include-parent and --no-include-parent are refused as removed before anything is sent", async () => {
    for (const flag of ["--include-parent", "--no-include-parent"]) {
      const { code, stdout } = await run([
        "issue-update",
        "--issue",
        "ACME-2",
        "--status",
        "in_progress",
        flag,
      ]);
      expect({ flag, code }).toEqual({ flag, code: 2 });
      expect(stdout).toStartWith("dispatch issue-update was not called: 1 problem\n");
      expect(stdout).toContain(`- ${flag} is no flag of dispatch issue-update any more:`);
      expect(stdout).toContain("send the status change without it");
      expect(stdout).not.toContain(`unknown flag ${flag}`);
    }
    expect(requests).toEqual([]);
  });

  test("the two flags beside another field are refused before anything is sent", async () => {
    for (const [flag, field] of [
      ["--include-children", "include_children"],
      ["--unlink-children", "unlink_children"],
    ] as const) {
      for (const [other, value, name] of [
        ["--title", "Renamed", "title"],
        ["--parent", "ACME-4", "parent"],
        ["--priority", "1", "priority"],
        ["--labels-add", "x", "labels_add"],
      ] as const) {
        const { code, stdout } = await run([
          "issue-update",
          "--issue",
          "ACME-2",
          "--status",
          "in_progress",
          flag,
          other,
          value,
        ]);
        expect({ flag, other: name, code }).toEqual({ flag, other: name, code: 2 });
        expect(stdout).toStartWith("dispatch issue-update was not called: 1 problem\n");
        expect(stdout).toContain(`- With ${field}, give status alone`);
        expect(stdout).toContain(`This call also names ${name}.`);
      }
      const alone = await run(["issue-update", "--issue", "ACME-2", flag]);
      expect(alone.code).toBe(2);
      expect(alone.stdout).toContain(
        `- status is required with ${field}. Add status, or drop ${field}.`
      );
    }
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("--include-children with --unlink-children is refused before anything is sent", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "backlog",
      "--include-children",
      "--unlink-children",
    ]);

    expect(code).toBe(2);
    expect(stdout.split("\n").slice(0, 2)).toEqual([
      "dispatch issue-update was not called: 1 problem",
      "- include_children does not go with unlink_children. The open children move with the issue or leave it, so name one of the two.",
    ]);
    expect(requests).toEqual([]);
  });

  test("--dry-run with --include-children sends nothing", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "in_progress",
      "--include-children",
      "--dry-run",
    ]);

    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({
      issue: "ACME-4",
      status: "in_progress",
      include_children: true,
    });
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("--include-children on a Dispatch without the route is refused after its retries", async () => {
    statusChange = "no route";
    const base = `http://127.0.0.1:${server.port}`;
    const waits: number[] = [];
    const error: unknown = await executeDispatchTool({
      tool: "dispatch_issue_update",
      args: { issue: "ACME-4", status: "in_progress", include_children: true },
      cwd: stateDir,
      host: "omp",
      sessionId: "ses-1",
      config: { url: base, credential: bearerCredential(TOKEN) },
      env: {},
      sleep: async (ms) => {
        waits.push(ms);
      },
    }).catch((thrown: unknown) => thrown);

    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).not.toBeInstanceOf(ToolInputError);
    expect(messageFor(error)).toBe(`NOT_FOUND: ${NO_ROUTE_ROLLING_RELEASE_MESSAGE}`);
    expect(waits).toHaveLength(3);
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "GET /api/v1/issues",
      ...Array(4).fill("PATCH /api/v2/issues/ACME-4"),
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a close with --include-children on a Dispatch without the option stores no reason", async () => {
    statusChange = "no route";
    const error = await closeError({ include_children: true });

    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(messageFor(error)).toBe(
      `NOT_FOUND: ${NO_ROUTE_ROLLING_RELEASE_MESSAGE} The status change's dry run did not pass, so the close was not sent and this call stored no reason`
    );
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "GET /api/v1/issues",
      ...Array(4).fill("PATCH /api/v2/issues/ACME-4 as a dry run"),
    ]);
  });

  test("a close on a Dispatch without the state write leaves the issue open, stores no reason and names the write", async () => {
    closeAnswer = "no route";
    const told =
      "This Dispatch has no PUT /api/v2/issues/{key}/state, the write that stores a reason with its close, so the close did not take effect and this call stored no reason. If no release is in progress, upgrade the server";

    const plain = await closeError({});

    expect(plain).toBeInstanceOf(DispatchServiceError);
    expect(messageFor(plain)).toBe(`NOT_FOUND: ${NO_ROUTE_ROLLING_RELEASE_MESSAGE} ${told}`);
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "PATCH /api/v2/issues/ACME-4 as a dry run",
      ...Array(4).fill("PUT /api/v2/issues/ACME-4/state"),
    ]);

    const renamed = await closeError({ title: "Parent closed with its tree" });

    expect(messageFor(renamed)).toStartWith(
      `NOT_FOUND: ${NO_ROUTE_ROLLING_RELEASE_MESSAGE} This call's other changes are already written (title "Parent closed with its tree"); this Dispatch has no PUT /api/v2/issues/{key}/state`
    );
  });

  function closeError(more: Readonly<Record<string, unknown>>): Promise<unknown> {
    return executeDispatchTool({
      tool: "dispatch_issue_update",
      args: { issue: "ACME-4", status: "done", reason: "Shipped.", ...more },
      cwd: stateDir,
      host: "omp",
      sessionId: "ses-1",
      config: { url: `http://127.0.0.1:${server.port}`, credential: bearerCredential(TOKEN) },
      env: {},
      sleep: async () => {},
    }).catch((thrown: unknown) => thrown);
  }
});

describe("a PARENT_STATUS_CONFLICT", () => {
  const childFlags = expect.stringMatching(/--unlink-children\b.*--include-children\b/);
  const reopenParent = expect.stringMatching(
    /\bdispatch issue-update --issue ACME-4 --status in_progress\b.*\bdispatch issue\b.*--parent\b/
  );

  function closedParentRefusal(
    of: string,
    parent: { readonly key: string; readonly title: string } = {
      key: "ACME-4",
      title: "Parent closed with its tree",
    }
  ): Answer {
    return {
      status: 409,
      body: {
        code: "PARENT_STATUS_CONFLICT",
        error: `this change would leave a parent's status out of line with its children's. ${parent.key} (done) is the parent of ${of} and is done. A closed issue has no open issue below it. Reopen ${parent.key} first, or put the issue under an open parent or none.`,
        issues: [{ key: parent.key, title: parent.title, status: "done", relation: "parent" }],
      },
    };
  }

  function openBelowRefusal(
    below: { readonly key: string; readonly title: string; readonly status: string },
    relation: "child" | "descendant",
    closing = "ACME-4"
  ): Answer {
    const where = relation === "child" ? `a child of ${closing}` : `below ${closing}`;
    return {
      status: 409,
      body: {
        code: "PARENT_STATUS_CONFLICT",
        error: `this change would leave a parent's status out of line with its children's. ${below.key} (${below.status}) is ${where} and is not done. A closed issue has no open issue below it.`,
        issues: [{ ...below, relation }],
      },
    };
  }

  const openChild = { key: "ACME-5", title: "Child in work", status: "todo" };

  // If this test fails because it is brittle, delete it.
  test("a PARENT_STATUS_CONFLICT prints each issue that holds it", async () => {
    const { changed: _, ...patchRefusal } = conflict.body;
    closeAnswer = { status: conflict.status, body: patchRefusal };
    const patch = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "done",
      "--reason",
      "Shipped.",
    ]);
    expect(patch.code).toBe(1);
    const patchLines = patch.stdout.split("\n");
    expect(patchLines[0]).toBe(
      `PARENT_STATUS_CONFLICT: ${errorOf(conflict)} The close did not take effect and this call stored no reason`
    );
    expect(patchLines.slice(1)).toEqual(["ACME-5 [todo] Child in work", childFlags, ""]);

    statusChange = conflictMidway;
    const midway = await run([
      "issue-update",
      "--issue",
      "ACME-7",
      "--status",
      "backlog",
      "--unlink-children",
    ]);
    expect(midway.code).toBe(1);
    const midwayLines = midway.stdout.split("\n");
    expect(midwayLines[0]).toBe(
      `PARENT_STATUS_CONFLICT: ${errorOf(conflictMidway)} The steps before the refusal changed ACME-8 (status todo -> done)`
    );
    expect(midwayLines.slice(1)).toEqual([
      "ACME-10 [triage] Filed between two steps",
      childFlags,
      "",
    ]);

    const createRefusal = closedParentRefusal("the new issue");
    createAnswer = createRefusal;
    const create = await run([
      "issue",
      "--project",
      "ACME",
      "--title",
      "A child of the parent",
      "--parent",
      "ACME-4",
    ]);
    expect(create.code).toBe(1);
    expect(create.stdout.split("\n")).toEqual([
      `PARENT_STATUS_CONFLICT: ${errorOf(createRefusal)}`,
      "ACME-4 [done] Parent closed with its tree",
      reopenParent,
      "",
    ]);
    expect(create.stdout).not.toContain("--include-parent");
  });

  test("a close refused for an issue below a closed child names --include-children and says --unlink-children leaves it", async () => {
    const refusal = openBelowRefusal(
      { key: "ACME-10", title: "Filed between two steps", status: "triage" },
      "descendant",
      "ACME-7"
    );
    closeAnswer = refusal;
    const close = await run([
      "issue-update",
      "--issue",
      "ACME-7",
      "--status",
      "done",
      "--reason",
      "Closing the tree.",
    ]);
    expect(close.code).toBe(1);
    const lines = close.stdout.split("\n");
    expect(lines[0]).toBe(
      `PARENT_STATUS_CONFLICT: ${errorOf(refusal)} The close did not take effect and this call stored no reason`
    );
    expect(lines.slice(1)).toEqual([
      "ACME-10 [triage] Filed between two steps",
      expect.stringMatching(/--include-children\b.*--unlink-children\b.*\bbelow a closed child\b/),
      "",
    ]);
  });

  test("a refused reparent says to reopen the parent it names first, then to send the reparent again", async () => {
    const refusal = closedParentRefusal("ACME-8");
    patchAnswer = refusal;
    const underClosed = await run(["issue-update", "--issue", "ACME-8", "--parent", "ACME-4"]);
    expect(underClosed.code).toBe(1);
    expect(underClosed.stdout.split("\n")).toEqual([
      `PARENT_STATUS_CONFLICT: ${errorOf(refusal)}`,
      "ACME-4 [done] Parent closed with its tree",
      expect.stringMatching(
        /\bdispatch issue-update --issue ACME-4 --status in_progress\b.*\bdispatch issue-update --issue ACME-8 --parent ACME-4\b.*--clear-parent\b/
      ),
      "",
    ]);
    expect(underClosed.stdout).not.toContain("--include-parent");

    const fenced = await run([
      "issue-update",
      "--issue",
      "ACME-8",
      "--parent",
      "ACME-4",
      "--expected-sequence",
      "7",
    ]);
    expect(fenced.code).toBe(1);
    expect(fenced.stdout.split("\n")[2]).toMatch(
      /\bdispatch issue-update --issue ACME-8 --parent ACME-4, with the call's other flags\b/
    );
  });

  test("a reparent beside a close refused for a child says to run the reparent first, then the close", async () => {
    const refusal = openBelowRefusal(openChild, "child");
    statusDryRun = refusal;
    const reparent = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--parent",
      "ACME-7",
      "--status",
      "done",
      "--reason",
      "Shipped.",
    ]);
    expect(reparent.code).toBe(1);
    const lines = reparent.stdout.split("\n");
    expect(lines[0]).toBe(
      `PARENT_STATUS_CONFLICT: ${errorOf(refusal)} The status change's dry run did not pass, so the close was not sent and this call stored no reason`
    );
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "PATCH /api/v2/issues/ACME-4 as a dry run",
    ]);
    expect(lines.slice(1)).toEqual([
      "ACME-5 [todo] Child in work",
      expect.stringMatching(
        /--unlink-children\b.*--include-children\b.*--status and --reason alone\b.*\bclosed issue takes no --parent\b.*\bdispatch issue-update --issue ACME-4 --parent ACME-7\b(?! --status)/
      ),
      "",
    ]);
  });

  test("a close beside --title refused for a child says the flags go with --status and --reason alone", async () => {
    const refusal = openBelowRefusal(openChild, "child");
    statusDryRun = refusal;
    const retitle = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "done",
      "--reason",
      "Shipped.",
      "--title",
      "Renamed",
    ]);
    expect(retitle.code).toBe(1);
    const lines = retitle.stdout.split("\n");
    expect(lines[0]).toStartWith(`PARENT_STATUS_CONFLICT: ${errorOf(refusal)}`);
    expect(requestOrder()).toEqual([
      "GET /api/v2/issues/ACME-4",
      "PATCH /api/v2/issues/ACME-4 as a dry run",
    ]);
    expect(lines.slice(1)).toEqual([
      "ACME-5 [todo] Child in work",
      expect.stringMatching(
        /--unlink-children\b.*--include-children\b.*--status and --reason alone\b.*\bcall of their own\b/
      ),
      "",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a refusal naming an issue of another project prints the lines of one naming an issue of the call's own project", async () => {
    const printed = async (
      refusal: Answer,
      argv: readonly string[],
      host: Record<string, string> = omp
    ): Promise<string[]> => {
      patchAnswer = refusal;
      closeAnswer = refusal;
      statusDryRun = refusal;
      const refused = await run(argv, host);
      expect(refused.code).toBe(1);
      return refused.stdout.split("\n");
    };

    const otherParent = { key: "BETA-1", title: "Epic of another project" };
    for (const [named, host] of [
      [["issue-update", "--issue", "ACME-8"], omp],
      [["issue-update"], { ...omp, LEGION_ISSUE: "ACME-8" }],
    ] as const) {
      const ownRefusal = closedParentRefusal("ACME-8");
      const own = await printed(ownRefusal, [...named, "--parent", "ACME-4"], host);
      expect(own).toEqual([
        `PARENT_STATUS_CONFLICT: ${errorOf(ownRefusal)}`,
        "ACME-4 [done] Parent closed with its tree",
        expect.stringMatching(/\bdispatch issue-update --issue ACME-4 --status in_progress\b/),
        "",
      ]);
      const otherRefusal = closedParentRefusal("ACME-8", otherParent);
      expect(await printed(otherRefusal, [...named, "--parent", "BETA-1"], host)).toEqual([
        `PARENT_STATUS_CONFLICT: ${errorOf(otherRefusal)}`,
        "BETA-1 [done] Epic of another project",
        ...own.slice(2).map((line) => line.replaceAll("ACME-4", "BETA-1")),
      ]);
    }

    const ownChild = openBelowRefusal(
      { key: "ACME-5", title: "Child in work", status: "in_progress" },
      "child"
    );
    const otherChild = openBelowRefusal(
      { key: "BETA-7", title: "Child of another project", status: "in_progress" },
      "child"
    );
    for (const argv of [
      ["issue-update", "--issue", "ACME-4", "--status", "done", "--reason", "Shipped."],
      [
        "issue-update",
        "--issue",
        "ACME-4",
        "--parent",
        "ACME-7",
        "--status",
        "done",
        "--reason",
        "Shipped.",
      ],
    ]) {
      const own = await printed(ownChild, argv);
      expect(own[0]).toStartWith(`PARENT_STATUS_CONFLICT: ${errorOf(ownChild)}`);
      expect(own.slice(1)).toEqual(["ACME-5 [in_progress] Child in work", childFlags, ""]);
      const other = await printed(otherChild, argv);
      expect(other[0]).toStartWith(`PARENT_STATUS_CONFLICT: ${errorOf(otherChild)}`);
      expect(other.slice(1)).toEqual([
        "BETA-7 [in_progress] Child of another project",
        ...own.slice(2),
      ]);
    }
  });
});

describe("dispatch issues --json", () => {
  // If this test fails because it is brittle, delete it.
  test("issues --json prints the listing as one JSON object with each issue's status, parent and labels and the total", async () => {
    listing = ACME.slice(0, 3);
    const { code, stdout } = await run(["issues", "--project", "ACME", "--json"]);

    expect(code).toBe(0);
    expect(sent("GET", "/api/v1/issues").search).toBe("?project=ACME&limit=50&offset=0");
    const printed = JSON.parse(stdout) as {
      readonly issues: readonly Record<string, unknown>[];
      readonly total: number;
      readonly offset: number;
      readonly limit: number;
    };
    expect(stdout).toBe(`${JSON.stringify(printed)}\n`);
    expect(Object.keys(printed)).toEqual(["issues", "total", "offset", "limit"]);
    expect({ total: printed.total, offset: printed.offset, limit: printed.limit }).toEqual({
      total: 3,
      offset: 0,
      limit: 50,
    });
    expect(
      printed.issues.map(({ key, status, parent, labels }) => ({ key, status, parent, labels }))
    ).toEqual([
      { key: "ACME-1", status: "backlog", parent: null, labels: ["epic"] },
      { key: "ACME-2", status: "backlog", parent: "ACME-1", labels: [] },
      { key: "ACME-3", status: "backlog", parent: "ACME-2", labels: [] },
    ]);
  });

  test("issues --json is printed whole on a host that cuts long output", async () => {
    listing = Array.from({ length: 400 }, (_, index) => ({
      key: `ACME-${index + 100}`,
      title: `Issue ${index + 100} of the long listing, with a title long enough to fill a row`,
      status: index % 2 === 0 ? "backlog" : "in_progress",
      parent: index === 0 ? null : "ACME-100",
    }));
    const claude = { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "ses-long" };

    const lines = await run(["issues", "--project", "ACME", "--all"], claude);
    expect(lines.code).toBe(0);
    expect(lines.stdout).toContain("(the full result, ");
    expect(lines.stdout.length).toBeLessThanOrEqual(25_001);

    const { code, stdout } = await run(["issues", "--project", "ACME", "--all", "--json"], claude);
    expect(code).toBe(0);
    expect(stdout.length).toBeGreaterThan(25_001);
    expect(stdout).not.toContain("(the full result, ");
    const printed = JSON.parse(stdout) as { readonly issues: readonly unknown[]; total: number };
    expect(printed.issues).toHaveLength(400);
    expect(printed.total).toBe(400);
  });
});

describe("a comment of Dispatch's system actor", () => {
  test("dispatch read shows a comment of the system actor with its author", async () => {
    const { code, stdout } = await run([
      "read",
      "--ref",
      `dispatch://ACME-3/comment/${COMMENT_ID}`,
    ]);

    expect(code).toBe(0);
    expect(stdout).toContain(`Comment:\n${COMMENT_ID} · system parent-status-rule\n`);
    expect(stdout).toContain(`Body: ${systemComment.body}\n`);
  });
});
