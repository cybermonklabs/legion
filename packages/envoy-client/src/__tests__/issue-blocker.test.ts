import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { DISPATCH_ANSWER_LOST } from "../dispatch-http";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
  readonly key: string | null;
}

const requests: Recorded[] = [];
const makeDirectory = temporaryDirectories("issue-blocker");
const TOKEN = fixtureSecret("dsp");

const ISSUE_ROUTE = "PATCH /api/v1/issues/{key}";

const ISSUE = { key: "ACME-1", project: "ACME", number: 1, title: "Widget", status: "todo" };

let answer: Record<string, unknown> = {};

let reply: (() => Response) | undefined;
let older = false;

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(
    async (request: Request) => {
      const { pathname } = new URL(request.url);
      const text = await request.text();
      const body: unknown = text === "" ? undefined : JSON.parse(text);
      requests.push({
        method: request.method,
        path: pathname,
        body,
        key: request.headers.get("Idempotency-Key"),
      });
      if (pathname === "/api/v1/issues/ACME-1" && request.method === "PATCH") {
        if (reply !== undefined) return reply();
        const issue = routeAnswer(ISSUE_ROUTE, { ...ISSUE, ...answer });
        if (older) delete issue.needs;
        return Response.json(issue);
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
  answer = {};
  reply = undefined;
  older = false;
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

function made(): string[] {
  return requests.map((request) => `${request.method} ${request.path}`);
}

function patchBody(): Record<string, unknown> {
  expect(made()).toEqual(["PATCH /api/v1/issues/ACME-1"]);
  return (requests[0] as Recorded).body as Record<string, unknown>;
}

const ADD = ["issue", "blocker", "add", "--issue", "ACME-1"];
const REMOVE = ["issue", "blocker", "remove", "--issue", "ACME-1"];

describe("issue-update takes no blocked-by flag", () => {
  // If this test fails because it is brittle, delete it.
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
      needs: ["ACME-2", "ACME-3", "ACME-4"],
      blocked_by: ["ACME-2", "ACME-3", "ACME-4"],
      needs_change: { added: ["ACME-2"], removed: [] },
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
      needs: ["ACME-2"],
      blocked_by: ["ACME-2"],
      needs_change: { added: [], removed: ["ACME-3"] },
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

  // If this test fails because it is brittle, delete it.
  test("a write that changes no link prints none changed, and a list left empty as none", async () => {
    answer = { needs: [], blocked_by: [], needs_change: { added: [], removed: [] } };

    const { code, stdout } = await run([...REMOVE, "--blocked-by", "ACME-2"]);

    expect(code, stdout).toBe(0);
    expect(stdout.split("\n")[0]).toBe(
      "ACME-1: blocked by none; removed none; not blocked by ACME-2"
    );
  });

  test("the list is the answer's needs where it holds one", async () => {
    answer = {
      blocked_by: [],
      needs: ["ACME-2", "ACME-5"],
      needs_change: { added: ["ACME-5"], removed: [] },
    };

    const { code, stdout } = await run([...ADD, "--blocked-by", "ACME-5"]);

    expect(code, stdout).toBe(0);
    expect(stdout.split("\n")[0]).toBe("ACME-1: blocked by ACME-2, ACME-5; added ACME-5");
  });
});

describe("against a Dispatch older than the blocker commands", () => {
  // If this test fails because it is brittle, delete it.
  test.each([
    ["add", [...ADD, "--blocked-by", "ACME-2"], "needs_add"],
    ["remove", [...REMOVE, "--blocked-by", "ACME-3"], "needs_remove"],
  ] as const)(
    "%s exits 1, says the server is older and the links did not change",
    async (verb, argv, member) => {
      older = true;
      answer = { blocked_by: ["ACME-2"] };

      const { code, stdout } = await run(argv);

      expect(code, stdout).toBe(1);
      expect(made()).toEqual(["PATCH /api/v1/issues/ACME-1"]);
      expect(stdout).toBe(
        `Dispatch answered ACME-1 without needs_change: this Dispatch server is older than dispatch issue blocker ${verb} and did not take ${member}, so the links of ACME-1 did not change; upgrade the server\n`
      );
    }
  );
});

describe("issue blocker add and remove take no clear flag", () => {
  test.each([
    ["add", ADD],
    ["remove", REMOVE],
  ] as const)(
    "%s --clear-blocked-by exits 2, sends nothing and lists no clear flag",
    async (verb, argv) => {
      const { code, stdout } = await run([...argv, "--clear-blocked-by"]);

      expect(code, stdout).toBe(2);
      expect(made()).toEqual([]);
      expect(stdout).toStartWith(
        `dispatch issue blocker ${verb} was not called: 1 problem\n- unknown flag --clear-blocked-by\n`
      );
      expect(stdout).toContain(
        "\n- Allowed flags: --issue, --issue-file, --blocked-by, --help, --dry-run\n"
      );
    }
  );
});

describe("a PATCH Dispatch refuses", () => {
  test.each([
    ["add", ADD, "needs_add"],
    ["remove", REMOVE, "needs_remove"],
  ] as const)("%s exits 1 and prints the refusal with its code", async (_verb, argv, member) => {
    const closed = { code: "ISSUE_CLOSED", error: "issue is closed" };
    reply = () => Response.json(closed, { status: 409 });

    const { code, stdout } = await run([...argv, "--blocked-by", "ACME-2"]);

    expect(code, stdout).toBe(1);
    expect(patchBody()).toMatchObject({ [member]: ["ACME-2"] });
    expect(requests[0]?.key).toBeString();
    expect(stdout).toStartWith("HTTP 409 ISSUE_CLOSED: issue is closed");
    expect(stdout).toContain("may or may not have taken effect");
    expect(stdout).toContain("Read the issue's blocked-by links with dispatch read --issue ACME-1");
  });
});

describe("a PATCH whose answer is lost", () => {
  const lost = [
    [
      IDEMPOTENCY_KEY_COMMITTED,
      "409 KEY_COMMITTED",
      () =>
        Response.json(
          { code: IDEMPOTENCY_KEY_COMMITTED, error: "the write landed and its answer was lost" },
          { status: 409 }
        ),
    ],
    [DISPATCH_ANSWER_LOST, "200 ANSWER_INVALID", () => Response.json({})],
    [
      IDEMPOTENCY_ANSWER_NOT_KEPT,
      "200 ANSWER_INVALID",
      () =>
        Response.json(
          { code: IDEMPOTENCY_ANSWER_NOT_KEPT },
          { headers: { [IDEMPOTENCY_REPLAYED_HEADER]: "?1" } }
        ),
    ],
  ] as const;
  const commands = [
    ["add", ADD, "needs_add"],
    ["remove", REMOVE, "needs_remove"],
  ] as const;
  const rows = commands.flatMap(([verb, argv, member]) =>
    lost.map(
      ([marker, observed, answer]) => [verb, marker, argv, member, observed, answer] as const
    )
  );

  // If this test fails because it is brittle, delete it.
  test.each(rows)(
    "%s answered %s exits 1 and says whether the links changed is unknown",
    async (_verb, _marker, argv, member, observed, answer) => {
      reply = answer;

      const { code, stdout } = await run([...argv, "--blocked-by", "ACME-2"]);

      expect(code, stdout).toBe(1);
      expect(patchBody()).toMatchObject({ [member]: ["ACME-2"] });
      expect(requests[0]?.key).toBeString();
      expect(stdout).toStartWith(`HTTP ${observed}: The response did not confirm the write.`);
      expect(stdout).toContain("may or may not have taken effect");
      expect(stdout).toEndWith(
        "Read the issue's blocked-by links with dispatch read --issue ACME-1 before making another change.\n"
      );
    }
  );
});
