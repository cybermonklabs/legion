import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { answerErrors, routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// `dispatch issue-update --expected-sequence <n>` from the surface: the real CLI, through
// `runDispatchCli`, against one fake Dispatch that serves ACME-1 and records every request before
// it routes it, so a request the command should not have sent is still on the record. It proves
// that the flag reaches the PATCH and the status change route as `expected_sequence`, that a
// 409 ISSUE_CHANGED ends the command with exit 1 naming the code, that a call without the flag
// sends no sequence, and that the command sends nothing for a sequence beside a reason, a value
// that is no whole number from 1, or a sequence with no field to write.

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

/** ACME-1's own members, which a PATCH answers with the sent fields applied; every other member
 *  is the route's least answer. Its last_seq is not the 7 the calls send, so a sequence taken
 *  from the command's own read shows. */
const ISSUE = {
  key: "ACME-1",
  project: "ACME",
  number: 1,
  title: "Widget",
  status: "in_progress",
  parent: null,
  blocked_by: [] as string[],
  last_seq: 9,
};

/** Dispatch's refusal of a write fenced on a sequence the issue has moved past, in the code and
 *  the words of `issue_patch.go` (packages/envoy/internal/dispatch/api). */
const ISSUE_CHANGED = {
  code: "ISSUE_CHANGED",
  error: "the issue changed since the sequence you read",
};

/** Whether the next PATCH is refused as another session's event moved the issue on. */
let changedSince = false;

/** `body` served with `status`, held to the answer `route` declares for that status. `routeAnswer`
 *  lays a refusal over the first branch that declares its members, which carries an `issues` list
 *  this refusal has not; Dispatch writes ISSUE_CHANGED as the plain error body. */
function refusal(route: string, status: number, body: Record<string, unknown>): Response {
  const errors = answerErrors(route, status, body);
  if (errors.length > 0) {
    throw new Error(`a stub's ${status} answer to ${route} is not one it declares: ${errors}`);
  }
  return Response.json(body, { status });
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
        return Response.json(routeAnswer("GET /api/v1/issues/{key}", { ...ISSUE, children: [] }));
      }
      if (pathname === "/api/v1/issues/ACME-1" && request.method === "PATCH") {
        if (changedSince) return refusal(ISSUE_ROUTE, 409, ISSUE_CHANGED);
        const sent = Object.entries((body ?? {}) as Record<string, unknown>).filter(
          ([field]) => field in ISSUE
        );
        return Response.json(routeAnswer(ISSUE_ROUTE, { ...ISSUE, ...Object.fromEntries(sent) }));
      }
      if (pathname === "/api/v1/issues/ACME-1/messages" && request.method === "POST") {
        return Response.json(
          routeAnswer("POST /api/v1/issues/{key}/messages", {
            id: "message-1",
            issue_key: "ACME-1",
          }),
          { status: 201 }
        );
      }
      if (pathname === "/api/v1/issues/ACME-1/status-change" && request.method === "POST") {
        const { status } = body as { status: string };
        return Response.json(
          routeAnswer("POST /api/v1/issues/{key}/status-change", {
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

const BLOCKED_BY = ["--blocked-by", "ACME-2", "--blocked-by", "ACME-3"];

describe("issue-update --expected-sequence", () => {
  test("fences the PATCH that replaces blocked_by on the sequence given", async () => {
    const { code, stdout } = await run([...BLOCKED_BY, "--expected-sequence", "7"]);

    expect(code, stdout).toBe(0);
    expect(made()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.blocked_by).toEqual(["ACME-2", "ACME-3"]);
    expect(patch.expected_sequence).toBe(7);
  });

  test("a write the issue moved past ends with ISSUE_CHANGED and exit 1", async () => {
    changedSince = true;

    const { code, stdout } = await run([...BLOCKED_BY, "--expected-sequence", "7"]);

    expect(code, stdout).toBe(1);
    expect(stdout).toContain(`${ISSUE_CHANGED.code}: ${ISSUE_CHANGED.error}`);
    expect(made()).toEqual(["GET /api/v1/issues/ACME-1", "PATCH /api/v1/issues/ACME-1"]);
  });

  test("without the flag the PATCH carries no sequence", async () => {
    const { code, stdout } = await run(BLOCKED_BY);

    expect(code, stdout).toBe(0);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.blocked_by).toEqual(["ACME-2", "ACME-3"]);
    expect(Object.keys(patch)).not.toContain("expected_sequence");
  });

  test("fences a clear of blocked_by too", async () => {
    const { code, stdout } = await run(["--clear-blocked-by", "--expected-sequence", "7"]);

    expect(code, stdout).toBe(0);
    const patch = bodyOf("PATCH", "/api/v1/issues/ACME-1");
    expect(patch.blocked_by).toEqual([]);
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
    expect(stdout).toContain("expected_sequence goes without reason");
    expect(made()).toEqual([]);
  });

  test("goes on the status change route with an option, and is left out without the flag", async () => {
    const fenced = await run(["--status", "todo", "--unlink-children", "--expected-sequence", "7"]);

    expect(fenced.code, fenced.stdout).toBe(0);
    expect(made()).toEqual([
      "GET /api/v1/issues/ACME-1",
      "POST /api/v1/issues/ACME-1/status-change",
    ]);
    const change = bodyOf("POST", "/api/v1/issues/ACME-1/status-change");
    expect(change).toMatchObject({ status: "todo", unlink_children: true, expected_sequence: 7 });

    requests.length = 0;
    const unfenced = await run(["--status", "todo", "--unlink-children"]);

    expect(unfenced.code, unfenced.stdout).toBe(0);
    expect(made()).not.toContain("PATCH /api/v1/issues/ACME-1");
    const plain = bodyOf("POST", "/api/v1/issues/ACME-1/status-change");
    expect(plain).toMatchObject({ status: "todo", unlink_children: true });
    expect(Object.keys(plain)).not.toContain("expected_sequence");
  });

  test("a value that is no whole number from 1 sends nothing", async () => {
    for (const value of ["0", "-1", "1.5", "x"]) {
      const { code, stdout } = await run(["--blocked-by", "ACME-2", "--expected-sequence", value]);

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
