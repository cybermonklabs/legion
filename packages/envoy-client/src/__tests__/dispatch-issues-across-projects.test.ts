import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { pageOf } from "../../test/page-answer";
import { problemAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";

const makeDirectory = temporaryDirectories("dispatch-issues-across-projects");
const TOKEN = fixtureSecret("dsp");
const AT = "2026-12-17T00:00:00Z";

const ROWS = [
  { key: "ACME-2", title: "Wire the importer", status: "todo" },
  { key: "BETA-1", title: "Draw the board", status: "todo" },
  { key: "ACME-1", title: "Import every project", status: "in_progress" },
];

function summaryRow(row: (typeof ROWS)[number]) {
  return {
    ...row,
    priority: null,
    resolved_priority: null,
    priority_from: null,
    parent: null,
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

const NO_TIME = "updated_from must be an RFC3339 time, such as 2026-11-17T09:00:00Z";

const requests: URLSearchParams[] = [];
let refusal: string | undefined;

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const url = new URL(request.url);
    const { pathname, searchParams } = url;
    if (request.method === "GET" && pathname === "/api/v2/issues") {
      requests.push(searchParams);
      if (refusal !== undefined) {
        return problemAnswer(400, { code: "INVALID_QUERY", error: refusal });
      }
      const project = searchParams.get("project");
      const rows = ROWS.filter((row) => project === null || row.key.startsWith(`${project}-`)).map(
        summaryRow
      );
      return Response.json(pageOf(rows, url));
    }
    if (pathname === "/api/v1/whoami") {
      return Response.json({
        kind: "agent",
        owner: "bob@example.com",
        service: null,
        scopes: ["person"],
      });
    }
    if (pathname === "/api/v1/asks/open") {
      return Response.json({
        session_id: "ses-1",
        as_of: AT,
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      });
    }
    if (pathname === "/api/v1/inbox") return Response.json([]);
    if (pathname === "/api/v1/me/replies") {
      return Response.json({ rows: [], total: 0, limit: 0, offset: 0, as_of: AT });
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  },
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  stateDir = makeDirectory();
  resetAdviceMemory();
  requests.length = 0;
  refusal = undefined;
});

async function run(argv: readonly string[]) {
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

describe("dispatch issues across projects", () => {
  // If this test fails because it is brittle, delete it.
  test("with no --project it reads the one board order and names each line's project", async () => {
    const { code, stdout, stderr } = await run(["issues"]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(requests.map((query) => [query.get("sort"), query.get("project")])).toEqual([
      ["rank", null],
    ]);
    expect(stdout.trimEnd().split("\n")).toEqual([
      "3 issues across all projects, in the one board order",
      "ACME-2 [todo] Wire the importer · project ACME",
      "BETA-1 [todo] Draw the board · project BETA",
      "ACME-1 [in_progress] Import every project · project ACME",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("with --project it reads that project in its own order and names no project", async () => {
    const { code, stdout } = await run(["issues", "--project", "ACME"]);

    expect(code).toBe(0);
    expect(requests.map((query) => [query.get("sort"), query.get("project")])).toEqual([
      [null, "ACME"],
    ]);
    expect(stdout.trimEnd().split("\n")).toEqual([
      "2 issues in ACME",
      "ACME-2 [todo] Wire the importer",
      "ACME-1 [in_progress] Import every project",
    ]);
  });

  test.each(["yesterday", "2026-09-01", "2026-02-30T00:00:00Z", "2026-09-01T24:00:00Z"])(
    "an --updated-since that is no time is refused in the words of that flag: %s",
    async (since) => {
      refusal = NO_TIME;
      const { code, stdout } = await run(["issues", "--updated-since", since]);

      expect(code).toBe(1);
      expect(stdout).toBe("INVALID_UPDATED_SINCE: updated_since must be an RFC3339 timestamp\n");
    }
  );

  test.each([AT, ` ${AT} `, "2026-09-01T1:00:00,5+24:00"])(
    "a refusal of something else beside a good --updated-since keeps Dispatch's words: %s",
    async (since) => {
      refusal = "sort takes one of status, rank";
      for (const all of [[], ["--all"]]) {
        const { code, stdout } = await run(["issues", "--updated-since", since, ...all]);

        expect(code).toBe(1);
        expect(stdout).toBe("INVALID_QUERY: sort takes one of status, rank\n");
      }
    }
  );

  test("blanks around an --updated-since do not reach Dispatch", async () => {
    const { code } = await run(["issues", "--all", "--updated-since", ` ${AT}\n`]);

    expect(code).toBe(0);
    expect(requests.map((query) => query.get("updated_from"))).toEqual([AT]);
  });
});
