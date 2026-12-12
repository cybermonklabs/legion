import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

// `dispatch issue blocker add|remove` and `dispatch issue-update`'s refusal of the blocked-by
// flags it took, from the surface: the real CLI, through `runDispatchCli`, against one stand-in
// Dispatch that records every request before it answers it, so a request the command should not
// have sent is still on the record. The stand-in answers each PATCH with the answer `answer` holds,
// and an unexpected request with a 500.

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("issue-blocker");
/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

const ISSUE_ROUTE = "PATCH /api/v1/issues/{key}";

/** ACME-1's own members, laid over the route's least answer. */
const ISSUE = { key: "ACME-1", project: "ACME", number: 1, title: "Widget", status: "todo" };

/**
 * The answer to the next PATCH: ACME-1 with `members` laid over it, and `beside` laid beside the
 * route's answer rather than through `routeAnswer`, so the stand-in can answer the members of a
 * Dispatch the route's document may not declare (`needs_change`, `needs`) and leave them out as an
 * older Dispatch does.
 */
let answer: { members: Record<string, unknown>; beside: Record<string, unknown> } = {
  members: {},
  beside: {},
};

// Behind Dispatch's keyed layer: each answer a handler gives a keyed write names the write's key
// back, as Dispatch's do; this stand-in's 500 for a request it does not expect names none.
const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(
    async (request: Request) => {
      const { pathname } = new URL(request.url);
      const text = await request.text();
      const body: unknown = text === "" ? undefined : JSON.parse(text);
      requests.push({ method: request.method, path: pathname, body });
      if (pathname === "/api/v1/issues/ACME-1" && request.method === "PATCH") {
        return Response.json({
          ...routeAnswer(ISSUE_ROUTE, { ...ISSUE, ...answer.members }),
          ...answer.beside,
        });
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
  answer = { members: {}, beside: {} };
  stateDir = makeDirectory();
  resetAdviceMemory();
});

async function run(argv: readonly string[]): Promise<{ code: number; stdout: string }> {
  let stdout = "";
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

/** The body of the run's one request, which the row requires to be the PATCH of ACME-1. */
function patchBody(): Record<string, unknown> {
  expect(made()).toEqual(["PATCH /api/v1/issues/ACME-1"]);
  return (requests[0] as Recorded).body as Record<string, unknown>;
}

const ADD = ["issue", "blocker", "add", "--issue", "ACME-1"];
const REMOVE = ["issue", "blocker", "remove", "--issue", "ACME-1"];

describe("issue-update takes no blocked-by flag", () => {
  test.each([[["--blocked-by", "ACME-2"]], [["--blocked-by=ACME-2"]], [["--clear-blocked-by"]]])(
    "issue-update %p exits 2, sends nothing and names both blocker commands",
    async (flags) => {
      const { code, stdout } = await run(["issue-update", "--issue", "ACME-1", ...flags]);

      expect(code, stdout).toBe(2);
      expect(made()).toEqual([]);
      expect(stdout).toStartWith("dispatch issue-update was not called: 1 problem\n");
      expect(stdout).toContain("dispatch issue blocker add --issue <KEY> --blocked-by <KEY>");
      expect(stdout).toContain("dispatch issue blocker remove --issue <KEY> --blocked-by <KEY>");
    }
  );
});

describe("issue blocker add and remove", () => {
  test("add sends one PATCH of needs_add and the actor, and prints the list, the keys added and the keys it held", async () => {
    answer = {
      members: { blocked_by: ["ACME-2", "ACME-3", "ACME-4"] },
      beside: { needs_change: { added: ["ACME-2"], removed: [] } },
    };

    const { code, stdout } = await run([
      ...ADD,
      "--blocked-by",
      "ACME-2",
      "--blocked-by",
      "ACME-3",
    ]);

    expect(code, stdout).toBe(0);
    const body = patchBody();
    expect(Object.keys(body).sort()).toEqual(["actor", "needs_add"]);
    expect(body.needs_add).toEqual(["ACME-2", "ACME-3"]);
    expect(stdout.split("\n")[0]).toBe(
      "ACME-1: blocked by ACME-2, ACME-3, ACME-4; added ACME-2; already blocked by ACME-3"
    );
  });

  test("remove sends one PATCH of needs_remove and the actor, and prints the list, the keys removed and the keys it did not hold", async () => {
    answer = {
      members: { blocked_by: ["ACME-2"] },
      beside: { needs_change: { added: [], removed: ["ACME-3"] } },
    };

    const { code, stdout } = await run([
      ...REMOVE,
      "--blocked-by",
      "ACME-3",
      "--blocked-by",
      "ACME-4",
    ]);

    expect(code, stdout).toBe(0);
    const body = patchBody();
    expect(Object.keys(body).sort()).toEqual(["actor", "needs_remove"]);
    expect(body.needs_remove).toEqual(["ACME-3", "ACME-4"]);
    expect(stdout.split("\n")[0]).toBe(
      "ACME-1: blocked by ACME-2; removed ACME-3; not blocked by ACME-4"
    );
  });

  test("a write that changes no link prints none changed, and a list left empty as none", async () => {
    answer = {
      members: { blocked_by: [] },
      beside: { needs_change: { added: [], removed: [] } },
    };

    const { code, stdout } = await run([...REMOVE, "--blocked-by", "ACME-2"]);

    expect(code, stdout).toBe(0);
    expect(stdout.split("\n")[0]).toBe(
      "ACME-1: blocked by none; removed none; not blocked by ACME-2"
    );
  });

  // A Dispatch that names the list `needs` answers it there, and its `blocked_by` is no list the
  // command prints.
  test("the list is the answer's needs where it holds one", async () => {
    answer = {
      members: { blocked_by: [] },
      beside: { needs: ["ACME-2", "ACME-5"], needs_change: { added: ["ACME-5"], removed: [] } },
    };

    const { code, stdout } = await run([...ADD, "--blocked-by", "ACME-5"]);

    expect(code, stdout).toBe(0);
    expect(stdout.split("\n")[0]).toBe("ACME-1: blocked by ACME-2, ACME-5; added ACME-5");
  });
});

// A Dispatch from before needs_add and needs_remove ignores them and answers the issue as it
// stands, with no needs_change. Here the issue already shows the asked change (ACME-2 linked for
// the add, ACME-3 not linked for the remove), so a check of the list alone would pass.
describe("against a Dispatch older than the blocker commands", () => {
  test.each([
    ["add", [...ADD, "--blocked-by", "ACME-2"], "needs_add"],
    ["remove", [...REMOVE, "--blocked-by", "ACME-3"], "needs_remove"],
  ] as const)(
    "%s exits 1, says the server is older and the links did not change",
    async (verb, argv, member) => {
      answer = { members: { blocked_by: ["ACME-2"] }, beside: {} };

      const { code, stdout } = await run(argv);

      expect(code, stdout).toBe(1);
      expect(made()).toEqual(["PATCH /api/v1/issues/ACME-1"]);
      expect(stdout).toBe(
        `Dispatch answered ACME-1 without needs_change: this Dispatch server is older than dispatch issue blocker ${verb} and did not take ${member}, so the links of ACME-1 did not change; upgrade the server\n`
      );
    }
  );
});
