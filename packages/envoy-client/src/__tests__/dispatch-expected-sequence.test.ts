import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import {
  answerErrors,
  answersOf,
  instance,
  routeAnswer,
  type Schema,
} from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// `dispatch issue-update` sequence fences and targeted link removal from the surface: the real CLI,
// `runDispatchCli`, against one fake Dispatch that serves ACME-1 and its child ACME-2 and records
// every request before it routes it, so a request the command should not have sent is still on
// the record.

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("dispatch-expected-sequence");
/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

const ISSUE_ROUTE = "PATCH /api/v1/issues/{key}";
const LIST_ROUTE = "GET /api/v1/issues";
const STATUS_CHANGE_ROUTE = "POST /api/v1/issues/{key}/status-change";

/** The fence's part of dispatch_issue_update's rule, as its refusal opens. */
const FENCE_RULE = "expected_sequence goes without reason and without status done";

/** ACME-1's own members, which a PATCH answers with the sent fields applied; every other member
 *  is the route's least answer. Its last_seq is not the 7 the calls send, except the midway
 *  call, which must pass the route's first check, so a sequence taken from the command's own
 *  read shows. */
const ISSUE = {
  key: "ACME-1",
  project: "ACME",
  number: 1,
  title: "Widget",
  status: "todo",
  parent: null,
  labels: [] as string[],
  last_seq: 9,
};

const LINKS = [
  { url: "https://ci.example/run/1", kind: "url" },
  { url: "https://github.com/acme/widgets/pull/7", kind: "github_pr" },
  { url: "https://docs.example/guide", kind: "document" },
];
const REMOVED_URL = "https://github.com/acme/widgets/pull/7";
const CONCURRENT_LINK = { url: "https://ci.example/run/2", kind: "url" };
type StoredIssue = typeof ISSUE & { external_links: { url: string; kind?: string }[] };
let storedIssue: StoredIssue = { ...ISSUE, external_links: [] };
let snapshotSequence: unknown = ISSUE.last_seq;

const CHILD = { key: "ACME-2", title: "Gadget", status: "backlog", parent: "ACME-1" };

/** Dispatch's refusal of a write fenced on a sequence the issue has moved past, in the code and
 *  the words of `issue_patch.go` (packages/envoy/internal/dispatch/api). */
const ISSUE_CHANGED = {
  code: "ISSUE_CHANGED",
  error: "the issue changed since the sequence you read",
};

/** The body of the status change route's refusal of a fenced call that another writer's event on
 *  the issue stopped, as the real server wrote it (`stale.json`,
 *  `TestStatusChangeAnswersMatchTheirFixtures` in packages/envoy/internal/dispatch/api), read from
 *  there rather than copied. */
function staleRefusal(): { readonly code: string; readonly error: string } {
  const path = join(
    import.meta.dir,
    "..",
    "..",
    "..",
    "envoy",
    "internal",
    "dispatch",
    "api",
    "testdata",
    "status-change",
    "stale.json"
  );
  const answer: unknown = JSON.parse(readFileSync(path, "utf-8"));
  const body =
    typeof answer === "object" && answer !== null && "body" in answer ? answer.body : undefined;
  if (
    typeof body !== "object" ||
    body === null ||
    !("code" in body && typeof body.code === "string") ||
    !("error" in body && typeof body.error === "string")
  ) {
    throw new Error(`${path} carries no refusal with a code and an error`);
  }
  return { ...body, code: body.code, error: body.error };
}

/** That refusal of a call that moves ACME-1 and its children into work, stopped between two
 *  steps, with the entry of the step that committed before it laid over its `changed`, as
 *  `writeStatusChangeRefusal` (status_change.go) writes it. The call's sequence matched ACME-1's
 *  last_seq when it arrived, so its plan passed; a status in work moves the issue the call names
 *  before its children, so ACME-1's own step committed first; another writer's event on ACME-1
 *  then stopped the call before ACME-2's step. */
const STOPPED_MIDWAY = {
  ...staleRefusal(),
  changed: [
    {
      key: ISSUE.key,
      status: "in_progress",
      parent: ISSUE.parent,
      previous_last_seq: ISSUE.last_seq,
      issue: routeAnswer(ISSUE_ROUTE, {
        ...ISSUE,
        status: "in_progress",
        last_seq: ISSUE.last_seq + 1,
      }),
    },
  ],
};

/** Whether the next PATCH is refused as another session's event moved the issue on. */
let changedSince = false;
let stoppedMidway = false;

/** `body` served with `status`, held to the answer `route` declares for that status. `routeAnswer`
 *  lays a refusal over the first branch that declares its members, which carries an `issues` list
 *  this refusal has not, and builds no unpaged listing, which is a list; Dispatch writes
 *  ISSUE_CHANGED as the plain error body, with the steps' entries on the status change route. */
function declared(route: string, status: number, body: unknown): Response {
  const errors = answerErrors(route, status, body);
  if (errors.length > 0) {
    throw new Error(`a stub's ${status} answer to ${route} is not one it declares: ${errors}`);
  }
  return Response.json(body, { status });
}

/** A row of ACME's unpaged listing, as `GET /api/v1/issues` answers it: the least row the route
 *  declares, with `row`'s members laid over it. */
function listed(row: {
  readonly key: string;
  readonly title: string;
  readonly status: string;
  readonly parent: string | null;
}): Record<string, unknown> {
  const unpaged = answersOf(LIST_ROUTE).find(({ schema }) => schema.type === "array");
  if (unpaged === undefined) throw new Error(`${LIST_ROUTE} declares no unpaged listing`);
  return { ...(instance(unpaged.schema.items as Schema, "least") as object), ...row };
}

// Behind Dispatch's keyed layer: each answer a handler gives a keyed write, the refusal among
// them, names the write's key back, as Dispatch's do; this stand-in's 500 for a request it does
// not expect names none.
const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(
    async (request: Request) => {
      const { pathname } = new URL(request.url);
      const text = await request.text();
      const body: unknown = text === "" ? undefined : JSON.parse(text);
      requests.push({ method: request.method, path: pathname, body });
      if (pathname === "/api/v1/issues/ACME-1" && request.method === "GET") {
        const { key, title, status } = CHILD;
        const child = {
          key,
          title,
          status,
          subtree_done: 0,
          subtree_total: 0,
          external_links: [],
          blockers: [],
        };
        const answer = routeAnswer("GET /api/v1/issues/{key}", {
          ...storedIssue,
          children: [{ ...child, active_at: "2026-01-01T00:00:01Z" }],
        });
        // An older or malformed answer must never produce an unfenced removal.
        if (snapshotSequence === undefined) delete answer.last_seq;
        else answer.last_seq = snapshotSequence;
        return Response.json(answer);
      }
      // --include-children reads the project's issues first, unpaged.
      if (pathname === "/api/v1/issues" && request.method === "GET") {
        const { key, title, status, parent } = ISSUE;
        return declared(LIST_ROUTE, 200, [listed({ key, title, status, parent }), listed(CHILD)]);
      }
      if (pathname === "/api/v1/issues/ACME-1" && request.method === "PATCH") {
        if (changedSince) {
          storedIssue = {
            ...storedIssue,
            title: "Changed elsewhere",
            last_seq: storedIssue.last_seq + 1,
            external_links: [...storedIssue.external_links, CONCURRENT_LINK],
          };
          return declared(ISSUE_ROUTE, 409, ISSUE_CHANGED);
        }
        const sent = Object.entries((body ?? {}) as Record<string, unknown>).filter(
          ([field]) => field in storedIssue
        );
        storedIssue = { ...storedIssue, ...(Object.fromEntries(sent) as Partial<StoredIssue>) };
        return Response.json(routeAnswer(ISSUE_ROUTE, storedIssue));
      }
      if (pathname === "/api/v1/issues/ACME-1/comments" && request.method === "POST") {
        return Response.json(
          routeAnswer("POST /api/v1/issues/{key}/comments", {
            id: "comment-1",
            issue_key: "ACME-1",
          }),
          { status: 201 }
        );
      }
      if (pathname === "/api/v1/issues/ACME-1/status-change" && request.method === "POST") {
        if (stoppedMidway) return declared(STATUS_CHANGE_ROUTE, 409, STOPPED_MIDWAY);
        const { status } = body as { status: string };
        return Response.json(
          routeAnswer(STATUS_CHANGE_ROUTE, {
            issue: { ...ISSUE, status },
            changed: [],
          })
        );
      }
      return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
    },
    { judged: (response) => response.status !== 500 }
  ),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  changedSince = false;
  stoppedMidway = false;
  storedIssue = { ...ISSUE, external_links: [] };
  snapshotSequence = ISSUE.last_seq;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

async function run(argv: readonly string[]): Promise<{ code: number; stdout: string }> {
  let stdout = "";
  const code = await runDispatchCli(
    ["issue-update", "--issue", "ACME-1", ...argv],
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
      stderr: () => {},
      readText: () => "",
      cwd: stateDir,
    }
  );
  return { code, stdout };
}

/** Every request the run made, as `METHOD path`, in the order it made them. */
function made(): string[] {
  return requests.map((request) => `${request.method} ${request.path}`);
}

/** The body of the one request of `method` to `path` the run made. */
function bodyOf(method: string, path: string): Record<string, unknown> {
  const matching = requests.filter((request) => request.method === method && request.path === path);
  expect(matching, `${method} ${path}`).toHaveLength(1);
  return (matching[0] as Recorded).body as Record<string, unknown>;
}

const LABELS = ["--label", "web", "--label", "api"];

describe("issue-update --expected-sequence", () => {
  test("fences the PATCH that replaces the labels on the sequence given", async () => {
    const { code, stdout } = await run([...LABELS, "--expected-sequence", "7"]);

    expect(code, stdout).toBe(0);
    expect(made()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.labels).toEqual(["web", "api"]);
    expect(patch.expected_sequence).toBe(7);
  });

  test("a write the issue moved past ends with ISSUE_CHANGED and exit 1", async () => {
    changedSince = true;

    const { code, stdout } = await run([...LABELS, "--expected-sequence", "7"]);

    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`${ISSUE_CHANGED.code}: ${ISSUE_CHANGED.error}`);
    expect(made()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
  });

  test("without the flag the PATCH carries no sequence", async () => {
    const { code, stdout } = await run(LABELS);

    expect(code, stdout).toBe(0);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.labels).toEqual(["web", "api"]);
    expect(Object.keys(patch)).not.toContain("expected_sequence");
  });

  test("fences a clear of the labels too", async () => {
    const { code, stdout } = await run(["--clear-labels", "--expected-sequence", "7"]);

    expect(code, stdout).toBe(0);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.labels).toEqual([]);
    expect(patch.expected_sequence).toBe(7);
  });

  test("beside a closing reason it sends nothing, naming the fence rule", async () => {
    const { code, stdout } = await run([
      "--status",
      "done",
      "--reason",
      "x",
      "--expected-sequence",
      "7",
    ]);

    expect(code, stdout).toBe(2);
    expect(stdout).toContain(FENCE_RULE);
    expect(made()).toEqual([]);
  });

  // The caller who adds the reason is not refused again for the fence.
  test("beside status done without a reason it sends nothing, naming the reason rule and the fence rule", async () => {
    const { code, stdout } = await run(["--status", "done", "--expected-sequence", "7"]);

    expect(code, stdout).toBe(2);
    expect(stdout).toContain("status done requires reason");
    expect(stdout).toContain(FENCE_RULE);
    expect(made()).toEqual([]);
  });

  test("goes on the status change route with an option, and is left out without the flag", async () => {
    const option = ["--status", "in_progress", "--include-children"];
    const fenced = await run([...option, "--expected-sequence", "7"]);

    expect(fenced.code, fenced.stdout).toBe(0);
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-1",
      "GET /api/v1/issues",
      "POST /api/v1/issues/ACME-1/status-change",
    ]);
    const change = bodyOf("POST", "/api/v1/issues/ACME-1/status-change");
    expect(change).toMatchObject({
      status: "in_progress",
      include_children: true,
      expected_sequence: 7,
    });

    requests.length = 0;
    const unfenced = await run(option);

    expect(unfenced.code, unfenced.stdout).toBe(0);
    expect(made()).not.toContain("PATCH /api/v1/issues/ACME-1");
    const plain = bodyOf("POST", "/api/v1/issues/ACME-1/status-change");
    expect(plain).toMatchObject({ status: "in_progress", include_children: true });
    expect(Object.keys(plain)).not.toContain("expected_sequence");
  });

  // The status change route checks the sequence again at each step, so another writer's event
  // between two steps stops the call there, and the step that committed before it stays.
  test("a status change stopped midway ends with ISSUE_CHANGED and exit 1, naming the step it wrote", async () => {
    stoppedMidway = true;

    const { code, stdout } = await run([
      "--status",
      "in_progress",
      "--include-children",
      "--expected-sequence",
      String(ISSUE.last_seq),
    ]);

    expect(code, stdout).toBe(1);
    expect(stdout).toContain(
      `${STOPPED_MIDWAY.code}: ${STOPPED_MIDWAY.error}; the steps before the refusal changed ACME-1 (status todo -> in_progress)`
    );
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-1",
      "GET /api/v1/issues",
      "POST /api/v1/issues/ACME-1/status-change",
    ]);
  });

  test("a value that is no whole number from 1 sends nothing", async () => {
    for (const value of ["0", "-1", "1.5", "x"]) {
      const { code, stdout } = await run(["--label", "web", "--expected-sequence", value]);

      expect(code, `${value}: ${stdout}`).toBe(2);
      expect(made(), value).toEqual([]);
    }
  });

  test("alone it names no field to write and sends nothing", async () => {
    const { code, stdout } = await run(["--expected-sequence", "7"]);

    expect(code, stdout).toBe(2);
    expect(made()).toEqual([]);
  });
});

describe("issue-update --remove-external-link", () => {
  test("removes only the exact URL in one fenced PATCH, preserving link objects, order and ordinary fields", async () => {
    storedIssue.external_links = LINKS;
    const { code, stdout } = await run(["--remove-external-link", REMOVED_URL]);

    expect(code, stdout).toBe(0);
    expect(made()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch).toEqual({
      external_links: [LINKS[0], LINKS[2]],
      expected_sequence: ISSUE.last_seq,
      actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
    });
    expect(storedIssue).toEqual({ ...ISSUE, external_links: [LINKS[0], LINKS[2]] });
    expect(stdout.split("\n")[0]).toBe(`ACME-1: unlinked ${REMOVED_URL} (2 links)`);
  });

  test("removing the last link sends an empty set in the same fenced PATCH", async () => {
    storedIssue.external_links = [{ url: REMOVED_URL, kind: "github_pr" }];
    const { code, stdout } = await run(["--remove-external-link", REMOVED_URL]);

    expect(code, stdout).toBe(0);
    expect(made()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.external_links).toEqual([]);
    expect(patch.expected_sequence).toBe(ISSUE.last_seq);
    expect(storedIssue.external_links).toEqual([]);
    expect(stdout.split("\n")[0]).toBe(`ACME-1: unlinked ${REMOVED_URL} (0 links)`);
  });

  test("a concurrent change refuses the removal without retrying or clearing and keeps the other writer's link", async () => {
    storedIssue.external_links = LINKS;
    changedSince = true;
    const { code, stdout } = await run(["--remove-external-link", REMOVED_URL]);

    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`${ISSUE_CHANGED.code}: ${ISSUE_CHANGED.error}`);
    expect(made()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.external_links).toEqual([LINKS[0], LINKS[2]]);
    expect(patch.expected_sequence).toBe(ISSUE.last_seq);
    expect(storedIssue.external_links).toEqual([...LINKS, CONCURRENT_LINK]);
    expect(storedIssue.title).toBe("Changed elsewhere");
  });

  test("a caller's explicit sequence takes precedence over this command's snapshot", async () => {
    storedIssue.external_links = LINKS;
    const { code, stdout } = await run([
      "--remove-external-link",
      REMOVED_URL,
      "--expected-sequence",
      "7",
    ]);

    expect(code, stdout).toBe(0);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.expected_sequence).toBe(7);
    expect(patch.external_links).toEqual([LINKS[0], LINKS[2]]);
  });

  test("a URL not linked from the issue is refused with exit 1 and no PATCH", async () => {
    for (const external_links of [LINKS, []]) {
      storedIssue.external_links = external_links;
      requests.length = 0;
      const url = `${REMOVED_URL}/`;
      const { code, stdout } = await run(["--remove-external-link", url, "--title", "Renamed"]);

      expect(code, stdout).toBe(1);
      expect(stdout.split("\n")[0]).toBe(`${url} is not linked from ACME-1. Nothing was sent.`);
      expect(made()).toEqual(["GET /api/v1/issues/ACME-1"]);
      expect(storedIssue).toEqual({ ...ISSUE, external_links });
    }
  });

  test("a missing or invalid snapshot sequence refuses the removal with no PATCH", async () => {
    storedIssue.external_links = LINKS;
    for (const sequence of [undefined, null, 0, -1, 1.5, "9", Number.MAX_SAFE_INTEGER + 1]) {
      snapshotSequence = sequence;
      requests.length = 0;
      const { code, stdout } = await run(["--remove-external-link", REMOVED_URL]);

      expect(code, `${sequence}: ${stdout}`).toBe(1);
      expect(stdout).toContain("without a valid last_seq. Nothing was sent.");
      expect(made()).toEqual(["GET /api/v1/issues/ACME-1"]);
      expect(storedIssue).toEqual({ ...ISSUE, external_links: LINKS });
    }
  });

  test("a caller's sequence permits removal when the snapshot has no sequence", async () => {
    storedIssue.external_links = LINKS;
    snapshotSequence = undefined;
    const { code, stdout } = await run([
      "--remove-external-link",
      REMOVED_URL,
      "--expected-sequence",
      "7",
    ]);

    expect(code, stdout).toBe(0);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.expected_sequence).toBe(7);
    expect(patch.external_links).toEqual([LINKS[0], LINKS[2]]);
  });

  test("additions, clear-all, a closing reason and status-change options are refused before network access", async () => {
    for (const fields of [
      ["--external-link", "https://ci.example/run/3"],
      ["--clear-external-links"],
      ["--reason", "Closing."],
      ["--status", "done"],
      ["--status", "done", "--reason", "Closing."],
      ["--status", "in_progress", "--include-children"],
      ["--status", "in_progress", "--unlink-children"],
      ["--status", "in_progress", "--include-parent"],
    ]) {
      const { code, stdout } = await run(["--remove-external-link", REMOVED_URL, ...fields]);

      expect(code, `${fields.join(" ")}: ${stdout}`).toBe(2);
      expect(made()).toEqual([]);
    }
  });
});
