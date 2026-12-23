import { afterAll, beforeEach, describe, expect, jest, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { StatusChangeEntry } from "@legion/contracts";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { executeDispatchTool, resetAdviceMemory } from "../dispatch-execute";
import { DispatchServiceError } from "../dispatch-http";
import { messageFor } from "../errors";
import { ToolInputError } from "../tool-input-errors";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

// The parent-status rule from the `dispatch` command: the two options of `dispatch issue-update`
// (`--include-children`, `--unlink-children`), which send `POST /api/v1/issues/{key}/status-change`
// in place of the PATCH, the refusal `--include-parent` gets now that Dispatch takes no such
// option, the refusal that names each issue holding the rule, `dispatch issues --json`, and a
// comment of Dispatch's system actor read back. One fake Dispatch serves the whole file, as in
// `priorities-command.test.ts`, and answers the route with the answers the real server wrote
// (`TestStatusChangeAnswersMatchTheirFixtures` in packages/envoy/internal/dispatch/api), read from
// there rather than copied. Each 200 answer carries the write_recipients that server answered,
// which the command prints after the issues (`withWriteRecipients`): the dry run's known empty
// audience, and the call's unknown one, since that test's server resolves no destination.

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly search: string;
  readonly body: unknown;
  readonly key: string | null;
}

/** One answer of the route as the real server wrote it: its status and its body. */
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

/** The refusal text a fixture's answer carries, which the CLI prints after the code. */
function errorOf(answer: Answer): string {
  const { error } = answer.body;
  if (typeof error !== "string") throw new Error("the fixture's answer carries no error text");
  return error;
}

/** `answer` as the route answers the same call made with `status` and written: the issue and each
 *  entry carry that status in place of the recorded one. */
function movedTo(answer: Answer, status: string): Answer {
  const issue = answer.body.issue as Record<string, unknown>;
  const entries = answer.body.changed as StatusChangeEntry[];
  return {
    status: answer.status,
    body: {
      ...answer.body,
      issue: { ...issue, status },
      changed: entries.map((entry) => ({ ...entry, issue: { ...entry.issue, status }, status })),
    },
  };
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("dispatch-status-rule");
/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");
const AT = "2026-01-01T00:00:01Z";
const MESSAGE_ID = "00000000-0000-4000-8000-0000000000aa";
const COMMENT_ID = "00000000-0000-4000-8000-0000000000bb";

/** One issue of project ACME as a read before the call finds it. The keys, titles and statuses
 *  are the fixtures' own; the statuses before the call are the ones the fixtures' calls moved
 *  them from. */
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

/** A row of the project's listing, as `GET /api/v1/issues` answers it. */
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

/** An issue as `GET /api/v1/issues/{key}` answers it: the issue the route's own answer carries,
 *  as the template, with this row's fields and its children. */
function details(row: Row) {
  const template = changed.body.issue as Record<string, unknown>;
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

/** What the listing answers next: the project's issues, or many of them for a long output. */
let listing: readonly Row[] = ACME;
/** What the status change route answers next, or no route, as a build older than it does. */
let statusChange: Answer | "no route" = changed;
/** What the route answers a dry run next, where it has the route. */
let statusDryRun: Answer = dryRun;
/** What a PATCH answers next: the issue, or a refusal. */
let patchAnswer: Answer | undefined;
/** What a create answers next. */
let createAnswer: Answer | undefined;
let noteRecipients: unknown;

/** The comment Dispatch's system actor writes on a child an option removed from its parent, in
 *  the words of `statusChangeRun.call` (packages/envoy/internal/dispatch/api/status_change.go). */
const systemComment = {
  id: COMMENT_ID,
  issue_key: "ACME-3",
  artifact_id: null,
  author: { kind: "system", id: "parent-status-rule" },
  body: "Dispatch removed this issue from ACME-2, because alice's status change of ACME-2 passed `unlink_children`. Dispatch keeps a parent's status in line with its children's: a closed issue has no open issue below it.",
  anchor: null,
  state: "open",
  reply_to: null,
  created_at: AT,
  updated_at: AT,
};

// Behind Dispatch's keyed layer: each answer a handler gives a keyed write, a refusal among them,
// names the write's key back, as Dispatch's do; the router's 404 for no route and this stand-in's
// 500 for a request it does not expect name none.
const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(
    async (request: Request) => {
      const { pathname, search, searchParams } = new URL(request.url);
      // Every read command reads whoami first (`whoami-stand-in.ts`); it is not recorded.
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
      const answer = (sent: Answer): Response => Response.json(sent.body, { status: sent.status });
      if (pathname === "/api/v1/issues" && request.method === "GET") {
        const rows = listing.map(summary);
        // A request with a page's limit is answered a page, and one without the unpaged array.
        if (!searchParams.has("limit")) return Response.json(rows);
        return Response.json({
          issues: rows,
          total: rows.length,
          limit: Number(searchParams.get("limit")),
          offset: Number(searchParams.get("offset")),
        });
      }
      if (
        pathname === "/api/v1/issues" &&
        request.method === "POST" &&
        createAnswer !== undefined
      ) {
        return answer(createAnswer);
      }
      const status = pathname.match(/^\/api\/v1\/issues\/(ACME-\d+)\/status-change$/);
      if (status !== null && request.method === "POST") {
        if (statusChange === "no route") {
          return Response.json(
            { code: "NOT_FOUND", error: `no route for POST ${pathname}` },
            { status: 404 }
          );
        }
        return answer(body?.dry_run === true ? statusDryRun : statusChange);
      }
      const messages = pathname.match(/^\/api\/v1\/issues\/(ACME-\d+)\/messages$/);
      if (messages !== null && request.method === "POST") {
        return Response.json(
          {
            id: MESSAGE_ID,
            issue_key: messages[1],
            author: body.actor,
            body: body.body,
            to: [],
            created_at: AT,
            deliveries: [],
            write_recipients: noteRecipients,
          },
          { status: 201 }
        );
      }
      const issue = ACME.find((row) => pathname === `/api/v1/issues/${row.key}`);
      if (issue !== undefined && request.method === "GET") return Response.json(details(issue));
      if (issue !== undefined && request.method === "PATCH") {
        return patchAnswer === undefined ? Response.json(details(issue)) : answer(patchAnswer);
      }
      if (pathname === `/api/v1/comments/${COMMENT_ID}`) {
        return Response.json({ comment: systemComment, replies: [] });
      }
      if (pathname === "/api/v1/references") {
        return Response.json({ node: { kind: "comment", id: COMMENT_ID }, edges: [] });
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
  createAnswer = undefined;
  noteRecipients = undefined;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

/** The host `run` acts as unless a case names another: Oh My Pi, which never cuts output. */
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
  // Run the same keyed stand-in without sockets so the clock can follow the retry schedule
  // without charging the waits for a real response against the command's deadline.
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

/** The one request of `method` to `path`, which must be the only one the run made. */
function sent(method: string, path: string): Recorded {
  const matching = requests.filter((request) => request.method === method && request.path === path);
  expect(
    matching.map((request) => request.search),
    `${method} ${path}`
  ).toHaveLength(1);
  return matching[0] as Recorded;
}

/** Every request the run made, as `METHOD path`, in the order it made them. */
function made(): string[] {
  return requests.map((request) => `${request.method} ${request.path}`);
}

describe("dispatch issue-update closes with a reason", () => {
  const issuePath = "/api/v1/issues/ACME-4";
  const dryRunPath = `${issuePath}/status-change`;
  const close = ["issue-update", "--issue", "ACME-4", "--status", "done", "--reason", "Shipped."];

  test.each([
    [409, "ISSUE_CHECKS_NOT_PASSING"],
    [503, "ISSUE_CHECKS_UNREADABLE"],
  ] as const)(
    "a close the dry run refuses with %i %s posts no reason and sends no close",
    async (status, refusal) => {
      const message = `Dispatch could not clear the release check (${status}).`;
      statusDryRun = { status, body: { code: refusal, error: message } };

      const { code, stdout } = await (status === 503 ? runOnRetryClock(close) : run(close));

      expect(made()[0]).toBe(`GET ${issuePath}`);
      const preflights = requests.slice(1);
      expect(preflights.length).toBeGreaterThan(0);
      for (const request of preflights) {
        expect(request).toMatchObject({
          method: "POST",
          path: dryRunPath,
          body: { dry_run: true, status: "done" },
        });
      }
      expect(code, stdout).toBe(1);
      expect(stdout).toContain(`${refusal}: ${message}`);
      expect(stdout).toContain("the reason was not posted and the close was not sent");
    }
  );

  test("a close whose link change the dry run refuses for its basis posts no reason and sends no close", async () => {
    const message = "Save your pull request link, repository and parent before closing.";
    const url = "https://github.com/acme/worker/pull/42";
    statusDryRun = { status: 409, body: { code: "ISSUE_CLOSE_BASIS_CHANGED", error: message } };

    const { code, stdout } = await run([
      ...close,
      "--external-link",
      url,
      "--repo",
      "acme/worker",
      "--clear-parent",
    ]);

    expect(made()).toEqual([`GET ${issuePath}`, `POST ${dryRunPath}`]);
    expect(sent("POST", dryRunPath).body).toMatchObject({
      dry_run: true,
      status: "done",
      external_links: [{ url }],
      repo: "acme/worker",
      parent: null,
    });
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`ISSUE_CLOSE_BASIS_CHANGED: ${message}`);
    expect(stdout).toContain("the reason was not posted and the close was not sent");
  });

  test.each(["passes", "answers PARENT_STATUS_CONFLICT"] as const)(
    "a plain close whose dry run %s posts the reason, then closes",
    async (answer) => {
      if (answer !== "passes") statusDryRun = conflict;
      patchAnswer = movedTo(dryRun, "done");

      const { code, stdout } = await run(close);

      expect(made()).toEqual([
        `GET ${issuePath}`,
        `POST ${dryRunPath}`,
        `POST ${issuePath}/messages`,
        `PATCH ${issuePath}`,
      ]);
      expect(sent("POST", dryRunPath).body).toMatchObject({ dry_run: true, status: "done" });
      expect(code, stdout).toBe(0);
    }
  );

  test("a close whose final PATCH Dispatch keeps answering 503 ISSUE_CHECKS_CHANGED says the reason was posted", async () => {
    const message = "The inputs to the release check keep changing. Try the close again.";
    patchAnswer = { status: 503, body: { code: "ISSUE_CHECKS_CHANGED", error: message } };
    noteRecipients = dryRun.body.write_recipients;

    const { code, stdout } = await runOnRetryClock(close);

    expect(made().slice(0, 3)).toEqual([
      `GET ${issuePath}`,
      `POST ${dryRunPath}`,
      `POST ${issuePath}/messages`,
    ]);
    const patches = requests.slice(3);
    expect(patches.length).toBeGreaterThan(1);
    const key = patches[0]?.key;
    expect(key).toBeTruthy();
    expect(patches).toEqual(
      patches.map(() => ({
        method: "PATCH",
        path: issuePath,
        search: "",
        body: expect.anything(),
        key,
      }))
    );
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`ISSUE_CHECKS_CHANGED: ${message}`);
    expect(stdout).toContain("The reason was posted; the issue stayed open");
    expect(stdout).toContain("Retrying this call posts its reason again");
    expect(stdout).toContain("Recipients: nobody.");
  });

  test.each([
    [409, "ISSUE_CHECKS_NOT_PASSING", "The release check failed."],
    [409, "ISSUE_CLOSE_BASIS_CHANGED", "Save your new repository before closing."],
    [503, "ISSUE_CHECKS_UNREADABLE", "Dispatch could not read the release check."],
  ] as const)(
    "a final PATCH refused with %i %s reports the posted reason and its recipients",
    async (status, refusal, message) => {
      patchAnswer = { status, body: { code: refusal, error: message } };
      noteRecipients = {
        known: true,
        items: [{ kind: "session", id: "ses-9", state: "routed" }],
        event_ids: [7],
      };

      const { code, stdout } = await (status === 503 ? runOnRetryClock(close) : run(close));

      expect(made().slice(0, 3)).toEqual([
        `GET ${issuePath}`,
        `POST ${dryRunPath}`,
        `POST ${issuePath}/messages`,
      ]);
      const patches = made().slice(3);
      if (status === 409) expect(patches).toHaveLength(1);
      else expect(patches.length).toBeGreaterThan(1);
      expect(patches).toEqual(patches.map(() => `PATCH ${issuePath}`));
      expect(code, stdout).toBe(1);
      expect(stdout).toContain(`${refusal}: ${message}`);
      expect(stdout).toContain("The reason was posted; the issue stayed open");
      expect(stdout).toContain(
        status === 409
          ? "Retrying this call posts its reason again, so fix what refused the close, then retry with a reason"
          : "Retrying this call posts its reason again, so retry with a reason"
      );
      expect(stdout).toContain("Recipients: session:ses-9 (routed).");
    }
  );

  test("an include-children close refused after preview reports the posted reason and its recipients", async () => {
    const message = "A child's release check failed.";
    statusChange = {
      status: 409,
      body: { code: "ISSUE_CHECKS_NOT_PASSING", error: message, changed: [] },
    };
    noteRecipients = dryRun.body.write_recipients;

    const { code, stdout } = await run([...close, "--include-children"]);

    expect(made()).toEqual([
      `GET ${issuePath}`,
      "GET /api/v1/issues",
      `POST ${dryRunPath}`,
      `POST ${issuePath}/messages`,
      `POST ${dryRunPath}`,
    ]);
    expect(requests[2]?.body).toMatchObject({
      dry_run: true,
      include_children: true,
      status: "done",
    });
    expect(requests[4]?.body).not.toHaveProperty("dry_run");
    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`ISSUE_CHECKS_NOT_PASSING: ${message}`);
    expect(stdout).toContain("The reason was posted; the issue stayed open");
    expect(stdout).toContain("Retrying this call posts its reason again");
    expect(stdout).toContain("Recipients: nobody.");
  });
});

describe("dispatch issue-update with an option of the status change", () => {
  // The route answers a call with include_children the entries of its dry run, each with the
  // issue it left beside it, so the dry run's record of the call, moved to the backlog, is the
  // answer here. Each line names the status the issue had before the call, which the read of the
  // project gives, since the answer names only the status after it: ACME-6 is a grandchild of
  // ACME-4.
  test("issue-update --include-children sends the status change and no PATCH", async () => {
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
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-4",
      "GET /api/v1/issues",
      "POST /api/v1/issues/ACME-4/status-change",
    ]);
    expect(sent("GET", "/api/v1/issues").search).toBe("?project=ACME");
    const body = sent("POST", "/api/v1/issues/ACME-4/status-change").body as Record<
      string,
      unknown
    >;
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

  /** The bodies of the status changes the run sent, in order. */
  function statusChanges(key: string): Record<string, unknown>[] {
    return requests
      .filter(
        (request) =>
          request.method === "POST" && request.path === `/api/v1/issues/${key}/status-change`
      )
      .map((request) => request.body as Record<string, unknown>);
  }

  // A close with include_children closes the open issues under the issue together with it, and
  // Dispatch takes it from every credential that may write the project. The reason is posted
  // first, as for every close, and the status change carries the option. Before the reason, the
  // call asks the route's dry run of the same status change, so a close Dispatch refuses posts no
  // reason. The dry run's record of that close, written, is the answer here. The stand-in's answer
  // to the posted reason names no write_recipients, so the result says its recipients are unknown.
  test("--include-children with --status done checks the status change, posts the reason, then closes the issue with the issues under it", async () => {
    statusChange = movedTo(dryRun, "done");
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "done",
      "--reason",
      "Shipped with its tree.",
      "--include-children",
    ]);

    expect(code).toBe(0);
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-4",
      "GET /api/v1/issues",
      "POST /api/v1/issues/ACME-4/status-change",
      "POST /api/v1/issues/ACME-4/messages",
      "POST /api/v1/issues/ACME-4/status-change",
    ]);
    const [check, body] = statusChanges("ACME-4");
    expect(Object.keys(body ?? {}).sort()).toEqual(["actor", "include_children", "status"]);
    expect(body).toMatchObject({ status: "done", include_children: true });
    expect(check).toEqual({ ...body, dry_run: true });
    expect(stdout).toBe(
      [
        "ACME-6: status in_progress -> done",
        "ACME-5: status todo -> done",
        `ACME-4: reason posted as message ${MESSAGE_ID} (dispatch://ACME-4/message/${MESSAGE_ID}); status in_progress -> done`,
        "Recipients: unknown.",
        "",
      ].join("\n")
    );
  });

  // A Dispatch from before the close with include_children took it from a token refuses it
  // 403 BROWSER_SIGN_IN_REQUIRED, and its dry run refuses it the same way: the call stops there,
  // with no reason on the issue and no close sent.
  test("a close whose dry run Dispatch refuses posts no reason and sends no close", async () => {
    const refusal = {
      code: "BROWSER_SIGN_IN_REQUIRED",
      error:
        "Only a person who is signed in at a browser can close the open issues under an issue together with it (include_children with done). This request presents a token.",
      changed: [],
    };
    statusDryRun = { status: 403, body: refusal };
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "done",
      "--reason",
      "Shipped with its tree.",
      "--include-children",
    ]);

    expect(code).toBe(1);
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-4",
      "GET /api/v1/issues",
      "POST /api/v1/issues/ACME-4/status-change",
    ]);
    expect(statusChanges("ACME-4")).toEqual([
      { status: "done", include_children: true, dry_run: true, actor: expect.anything() },
    ]);
    expect(stdout).toBe(
      `BROWSER_SIGN_IN_REQUIRED: ${refusal.error} The status change's dry run did not pass, so the reason was not posted and the close was not sent\n`
    );
  });

  // A dry run answers 409 PARENT_STATUS_CONFLICT as the rule is on, whatever Dispatch's setting,
  // so that answer does not say the call is refused: the reason is posted and the call is sent,
  // and the call's own answer says whether Dispatch took it.
  test("a close whose dry run answers PARENT_STATUS_CONFLICT still posts the reason and sends the close", async () => {
    statusDryRun = conflict;
    statusChange = movedTo(dryRun, "done");
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-4",
      "--status",
      "done",
      "--reason",
      "Shipped with its tree.",
      "--include-children",
    ]);

    expect(code, stdout).toBe(0);
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-4",
      "GET /api/v1/issues",
      "POST /api/v1/issues/ACME-4/status-change",
      "POST /api/v1/issues/ACME-4/messages",
      "POST /api/v1/issues/ACME-4/status-change",
    ]);
    expect(stdout).toContain(`ACME-4: reason posted as message ${MESSAGE_ID}`);
  });

  // A refusal lists every problem of the call, so its caller fixes all of them and calls once, and
  // so it does when the call names no owner: with no --issue and no LEGION_ISSUE, a document named
  // rows.jsonl breaks the owner part of dispatch artifact's rule and its Markdown-name part.
  // Supplying the owner alone still leaves the name, so the first refusal names both.
  test("dispatch artifact with no owner and a name that is not Markdown names both problems before anything is sent", async () => {
    const { code, stdout } = await run(["artifact", "--name", "rows.jsonl", "--content", "c"]);

    expect(code).toBe(2);
    expect(stdout).toContain("issue is required; supply issue or set LEGION_ISSUE");
    expect(stdout).toContain('"rows.jsonl" is not a Markdown name');
    expect(stdout).not.toContain("Exactly one of issue and project is required");
    expect(requests).toEqual([]);
  });

  // A call that names no owner keeps every other problem of its rule in the refusal, for every
  // command (the architect's ruling of 2026-11-21 on this change's CLI). dispatch issue-update's
  // issue is a field its schema requires, so with neither --issue nor LEGION_ISSUE the reason's and
  // the options' parts must still be named beside the missing issue: supplying the issue alone
  // leaves both, and the next call is refused again for them.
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
    expect(stdout).toContain("status done requires reason");
    expect(stdout).toContain("include_children does not go with unlink_children");
    expect(requests).toEqual([]);
  });

  // The same holds for a second command whose schema requires issue: a request for changes with
  // no reason and no owner names the missing reason (`REVIEW_REASON_RULE` in
  // packages/contracts/src/dispatch-tools.ts) beside the missing issue.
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

  // dispatch suggest's rule refuses the owner and the document in one sentence
  // (`NAMED_DOCUMENT_OWNER_RULE` in packages/contracts/src/dispatch-tools.ts). With no owner and
  // neither --artifact nor --ref, the refusal names the unnamed document beside the missing issue:
  // supplying the issue alone leaves the document unnamed, and the next call is refused again.
  test("suggest with no owner and no --artifact or --ref names both problems before anything is sent", async () => {
    const { code, stdout } = await run(["suggest", "--quote", "a", "--replace-with", "b"]);

    expect(code).toBe(2);
    expect(stdout).toContain("issue is required; supply issue or set LEGION_ISSUE");
    expect(stdout).toContain("artifact or ref must name the document");
    expect(requests).toEqual([]);
  });

  // The fixture's call moves ACME-2, under an epic on the backlog, into work and unlinks its open
  // child: Dispatch takes it under that held epic and moves nothing above ACME-2.
  test("issue-update --unlink-children sends the status change and no PATCH", async () => {
    const { code, stdout } = await run([
      "issue-update",
      "--issue",
      "ACME-2",
      "--status",
      "in_progress",
      "--unlink-children",
    ]);

    expect(code).toBe(0);
    // The issue's own read names its children, which is every issue the option removes, so the
    // call reads nothing more.
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-2",
      "POST /api/v1/issues/ACME-2/status-change",
    ]);
    const body = sent("POST", "/api/v1/issues/ACME-2/status-change").body as Record<
      string,
      unknown
    >;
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

  // Dispatch takes no include_parent any more, and takes a body that still sends it as the body
  // without it: a status change that reopens an issue moves the closed issues above it itself. So
  // the command takes no such flag, and refuses each spelling it had, saying it was removed and
  // what to send in its place, before anything is sent, rather than naming an unknown flag.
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
      // An option says what happens when the status changes, so it needs the status.
      const alone = await run(["issue-update", "--issue", "ACME-2", flag]);
      expect(alone.code).toBe(2);
      expect(alone.stdout).toContain(
        `- status is required with ${field}. Add status, or drop ${field}.`
      );
    }
    expect(requests).toEqual([]);
  });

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

  // The CLI's own dry run prints the arguments and sends nothing: it asks Dispatch no dry run
  // of its own, as only a `dispatch result` record's does.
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

  // The CLI asks a route no build answered three more times, 1, 2 and 4 s apart (jittered), as
  // every write does, before it says so. runDispatchCli takes no wait of its own, so this row calls
  // the executor it runs with a wait that returns at once (`sleep`), as dispatch-review.test.ts
  // does. The CLI prints `messageFor` of what the executor throws, and exits 1 for any error that
  // is no ToolInputError.
  test("--include-children on a Dispatch without the route is refused after its retries and sends no PATCH", async () => {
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
    expect(messageFor(error)).toBe(
      `NOT_FOUND: Dispatch at ${base} answered no route for POST /api/v1/issues/ACME-4/status-change each time the status change was sent. This build is older than that route, so it takes no include_children or unlink_children, and nothing changed. No PATCH was sent in its place, since a PATCH would write the status without the option.`
    );
    expect(waits).toHaveLength(3);
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-4",
      "GET /api/v1/issues",
      ...Array(4).fill("POST /api/v1/issues/ACME-4/status-change"),
    ]);
  });

  // A close's dry run goes to the same route, so a Dispatch without it is told the same way before
  // the reason is posted, and the issue gets no reason.
  test("a close with --include-children on a Dispatch without the route posts no reason", async () => {
    statusChange = "no route";
    const base = `http://127.0.0.1:${server.port}`;
    const error: unknown = await executeDispatchTool({
      tool: "dispatch_issue_update",
      args: { issue: "ACME-4", status: "done", reason: "Shipped.", include_children: true },
      cwd: stateDir,
      host: "omp",
      sessionId: "ses-1",
      config: { url: base, credential: bearerCredential(TOKEN) },
      env: {},
      sleep: async () => {},
    }).catch((thrown: unknown) => thrown);

    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(messageFor(error)).toBe(
      `NOT_FOUND: Dispatch at ${base} answered no route for POST /api/v1/issues/ACME-4/status-change each time the status change was sent. This build is older than that route, so it takes no include_children or unlink_children, and nothing changed. No PATCH was sent in its place, since a PATCH would write the status without the option. The status change's dry run did not pass, so the reason was not posted and the close was not sent`
    );
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-4",
      "GET /api/v1/issues",
      ...Array(4).fill("POST /api/v1/issues/ACME-4/status-change"),
    ]);
  });
});

describe("a PARENT_STATUS_CONFLICT", () => {
  // The line after the issues says what to do next; the flags and commands it names are the
  // stable part, and the words around them are the CLI's to change.
  const childFlags = expect.stringMatching(/--unlink-children\b.*--include-children\b/);
  // A create takes no flag that reopens its parent: reopen it with a plain status change, or file
  // under an open one or none.
  const reopenParent = expect.stringMatching(
    /\bdispatch issue-update --issue ACME-4 --status in_progress\b.*\bdispatch issue\b.*--parent\b/
  );

  /** Dispatch's refusal of a create or a move that puts `of` under `parent`, closed, in the words
   *  of `parentStatusConflict.Error` (packages/envoy/internal/dispatch/api/parent_status_rule.go):
   *  the sentence that names the parent, the rule, and the two ways on. The route's recorded
   *  answers name no parent, so this one is written here. */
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

  /** Dispatch's refusal of a close of `closing` while `below` is open below it: as its child, or
   *  as the nearest open issue below a closed child of it (`descendant`). */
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

  // Whichever command Dispatch refuses, the CLI prints the refusal, each issue that holds the
  // rule as `KEY [status] title`, and what the refused command's caller does next, and exits 1,
  // as it prints a near copy's refusal: a refused close names the flags of `dispatch issue-update`
  // that answer the open issues under it, and a create under a closed parent says how to reopen
  // it or file elsewhere.
  test("a PARENT_STATUS_CONFLICT prints each issue that holds it", async () => {
    // The PATCH's refusal, which carries no `changed`, after the close's reason landed.
    const { changed: _, ...patchRefusal } = conflict.body;
    patchAnswer = { status: conflict.status, body: patchRefusal };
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
    expect(patchLines[0]).toStartWith(
      `PARENT_STATUS_CONFLICT: ${errorOf(conflict)} The reason already landed as message ${MESSAGE_ID}`
    );
    expect(patchLines.slice(1)).toEqual(["ACME-5 [todo] Child in work", childFlags, ""]);

    // The status change refused midway: the steps before the refusal changed ACME-8, and the
    // refusal names the child filed between two steps. The fake answers the refusal the real
    // server wrote for such a call, made with include_children: the CLI prints a refusal the same
    // whichever option the call passed.
    statusChange = conflictMidway;
    const midway = await run([
      "issue-update",
      "--issue",
      "ACME-7",
      "--status",
      "done",
      "--reason",
      "Closing the tree.",
      "--unlink-children",
    ]);
    expect(midway.code).toBe(1);
    const midwayLines = midway.stdout.split("\n");
    expect(midwayLines[0]).toStartWith(
      `PARENT_STATUS_CONFLICT: ${errorOf(conflictMidway)} The steps before the refusal changed ACME-8 (status todo -> done); the reason already landed as message ${MESSAGE_ID}`
    );
    expect(midwayLines.slice(1)).toEqual([
      "ACME-10 [triage] Filed between two steps",
      childFlags,
      "",
    ]);

    // A create under a closed parent takes none of those flags: it is told to reopen the parent
    // first, with a plain status change, which moves the closed issues above that parent too, or
    // to file the issue under an open parent or none.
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

  // A close is refused for an issue below a closed child of it (`descendant`). --unlink-children
  // removes only the open children, so it leaves that issue; --include-children closes it with
  // the issue the call names.
  test("a close refused for an issue below a closed child names --include-children and says --unlink-children leaves it", async () => {
    const refusal = openBelowRefusal(
      { key: "ACME-10", title: "Filed between two steps", status: "triage" },
      "descendant",
      "ACME-7"
    );
    patchAnswer = refusal;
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
    expect(lines[0]).toStartWith(
      `PARENT_STATUS_CONFLICT: ${errorOf(refusal)} The reason already landed as message ${MESSAGE_ID}`
    );
    expect(lines.slice(1)).toEqual([
      "ACME-10 [triage] Filed between two steps",
      expect.stringMatching(/--include-children\b.*--unlink-children\b.*\bbelow a closed child\b/),
      "",
    ]);
  });

  // A move is refused for the closed parent the call names, which the issue is not under yet,
  // and no flag of dispatch issue-update reopens it. A plain status change of that parent reopens
  // it, and Dispatch moves the closed issues above it with it, so the caller is told to reopen it
  // first and send the reparent again, or to name an open parent or none.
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

    // Reopening the parent writes no event on ACME-8, so a fenced reparent keeps its sequence
    // among the call's other flags.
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

  // A move that also closes the issue is refused for an open child against that close. The flags
  // that answer the child go with --status and --reason alone, and a closed issue takes no
  // --parent, so the caller is told to run the reparent first, without the close, and the close
  // after it in a call of its own.
  test("a reparent beside a close refused for a child says to run the reparent first, then the close", async () => {
    const refusal = openBelowRefusal(openChild, "child");
    patchAnswer = refusal;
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
    expect(lines[0]).toStartWith(
      `PARENT_STATUS_CONFLICT: ${errorOf(refusal)} The reason already landed as message ${MESSAGE_ID}`
    );
    expect(lines.slice(1)).toEqual([
      "ACME-5 [todo] Child in work",
      expect.stringMatching(
        /--unlink-children\b.*--include-children\b.*--status and --reason alone\b.*\bclosed issue takes no --parent\b.*\bdispatch issue-update --issue ACME-4 --parent ACME-7\b(?! --status)/
      ),
      "",
    ]);
  });

  // A close beside another field is refused for an open child. The flags that answer the child
  // go with --status and --reason alone, so the caller is told to send the other change in a call
  // of its own.
  test("a close beside --title refused for a child says the flags go with --status and --reason alone", async () => {
    const refusal = openBelowRefusal(openChild, "child");
    patchAnswer = refusal;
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
    expect(lines.slice(1)).toEqual([
      "ACME-5 [todo] Child in work",
      expect.stringMatching(
        /--unlink-children\b.*--include-children\b.*--status and --reason alone\b.*\bcall of their own\b/
      ),
      "",
    ]);
  });

  // Since main's #4896 a parent may be an issue of another project. A credential that names one
  // project writes an issue of another project in each step of a status change, as a credential
  // that names no project does. Only a private project it does not name is refused, and no
  // project is private yet. So a refusal that names an issue of another project prints the same
  // lines as one that names an issue of the call's own project: the refusal, the issue, and what
  // to do next, with no line that says the credential is refused a step. This holds whether the
  // call names its issue by --issue or by LEGION_ISSUE.
  test("a refusal naming an issue of another project prints the lines of one naming an issue of the call's own project", async () => {
    /** The lines `argv` prints, under `host`, when Dispatch refuses it with `refusal`. */
    const printed = async (
      refusal: Answer,
      argv: readonly string[],
      host: Record<string, string> = omp
    ): Promise<string[]> => {
      patchAnswer = refusal;
      const refused = await run(argv, host);
      expect(refused.code).toBe(1);
      return refused.stdout.split("\n");
    };

    // A move of ACME-8 refused for the closed parent it names: ACME-4, of its own project, or
    // BETA-1, of another. The lines are the same but for the parent's key and title.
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

    // A close of ACME-4 refused for its open child, which --unlink-children and
    // --include-children would answer, alone and beside a reparent: ACME-5, of its own project, or
    // BETA-7, of another.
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
  test("issues --json prints the listing as one JSON object with each issue's status, parent and labels and the total", async () => {
    listing = ACME.slice(0, 3);
    const { code, stdout } = await run(["issues", "--project", "ACME", "--json"]);

    expect(code).toBe(0);
    expect(sent("GET", "/api/v1/issues").search).toBe("?project=ACME&limit=50&offset=0");
    // One object and nothing else, on one line.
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

  // Claude Code reads back at most 30,000 characters of a command's output, so the CLI cuts a
  // longer result at 25,000 and writes it whole to a file. A cut object is no JSON object, so the
  // listing goes out whole.
  test("issues --json is printed whole on a host that cuts long output", async () => {
    listing = Array.from({ length: 400 }, (_, index) => ({
      key: `ACME-${index + 100}`,
      title: `Issue ${index + 100} of the long listing, with a title long enough to fill a row`,
      status: index % 2 === 0 ? "backlog" : "in_progress",
      parent: index === 0 ? null : "ACME-100",
    }));
    const claude = { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "ses-long" };

    // The control: the same listing as lines is cut on that host.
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
  // Each issue an option changes gets a comment written as the system actor
  // `{kind: "system", id: "parent-status-rule"}`, which `dispatch read` names as its author.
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
