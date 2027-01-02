import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { DISPATCH_AS_OF_TOKEN_NOT_SERVED, type OpenAsk } from "@legion/contracts";
import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { dispatchEntry } from "../../test/dispatch-entry";
import { pageOf } from "../../test/page-answer";
import { routeAnswer } from "../../test/route-answers";
import { AT, UUID } from "./dispatch-command-surface-responses";

const bun = hostTool("bun") ?? "bun";
const ENTRY = dispatchEntry();
const LIST = "/api/v2/issues";
const PROJECTS = "/api/v2/projects";
const DOCUMENTS = "/api/v2/projects/CORE/artifacts";
const SESSION = "next-issue-session";
const TOKEN = fixtureSecret("dsp");
const makeDirectory = temporaryDirectories("dispatch-next-issue");

interface RecordedRequest {
  method: string;
  path: string;
  query: Record<string, string>;
  keys: string[];
}

let home: string;
let server: Bun.Server<undefined>;
let requests: RecordedRequest[];
let issues: ListedIssue[];
let asks: OpenAsk[];
let projectSeen: boolean;
let failures: Map<string, { status: number; body: unknown }>;
let order: string[];
let refusal: { status: number; body: unknown } | undefined;
let afterListPage: (() => void) | undefined;

type ListedIssue = Pick<IssueListItemV2, "key" | "eligible" | "blocked_by" | "open_asks">;

function listed(key: string, held: Partial<ListedIssue> = {}): ListedIssue {
  return { key, eligible: true, blocked_by: [], open_asks: 0, ...held };
}

const numberOf = ({ key }: ListedIssue) => Number(key.split("-")[1]);

function inOrderOfCreation(rows: readonly ListedIssue[]): ListedIssue[] {
  return [...rows].sort((left, right) => numberOf(left) - numberOf(right));
}

function openAsk(key: string): OpenAsk {
  return {
    id: UUID,
    ref: `dispatch://${key}/ask/${UUID}`,
    question: "Which release should run?",
    kind: "question",
    urgency: "med",
    created_at: AT,
    age_seconds: 0,
    priority: null,
    resolved_priority: null,
    priority_from: null,
    owner: { issue: { key, title: "Native workspace", assignee: null } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
    waiting_on_person: "person@example.com",
  };
}

const OWN_RANK = { inherits: false, rank_chain: [], rank_inputs: [], done_boundary: [] };

function rankedPage(keys: readonly string[]): unknown {
  const items = order
    .filter((key) => keys.includes(key))
    .map((key) => ({
      key,
      delivery_rank: {
        sort_key: String(order.indexOf(key)).padStart(5, "0"),
        ...OWN_RANK,
        stack_lending: [],
      },
    }));
  return { items, total: items.length, limit: 250, offset: 0, next: null, read_at: AT };
}

function printed(keys: readonly string[]): unknown {
  return {
    order: keys.map((issue) => ({ issue, ...OWN_RANK })),
    stack_lending: [],
    read_at: AT,
  };
}

beforeEach(() => {
  requireHostTools("bun");
  home = makeDirectory();
  requests = [];
  issues = [listed("CORE-1")];
  asks = [];
  projectSeen = true;
  failures = new Map();
  order = ["CORE-1"];
  refusal = undefined;
  afterListPage = undefined;
  server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async (request: Request) => {
      const target = new URL(request.url);
      requests.push({
        method: request.method,
        path: target.pathname,
        query: Object.fromEntries(target.searchParams),
        keys: target.searchParams.getAll("key"),
      });
      const failure = failures.get(target.pathname);
      if (failure !== undefined) return Response.json(failure.body, { status: failure.status });
      if (target.searchParams.get("sort") === "delivery_rank") {
        return refusal === undefined
          ? Response.json(rankedPage(target.searchParams.getAll("key")))
          : Response.json(refusal.body, {
              status: refusal.status,
              headers: { "Retry-After": "1" },
            });
      }
      if (request.method === "GET" && target.pathname === LIST) {
        const page = pageOf(
          target.searchParams.get("sort") === "created" ? inOrderOfCreation(issues) : issues,
          target
        );
        afterListPage?.();
        return Response.json(page);
      }
      if (request.method === "GET" && target.pathname === DOCUMENTS) {
        return projectSeen
          ? Response.json(pageOf([], target))
          : Response.json(
              { code: "PROJECT_NOT_FOUND", error: "project not found" },
              { status: 404 }
            );
      }
      if (request.method === "GET" && target.pathname === "/api/v1/asks/open") {
        return Response.json(routeAnswer("GET /api/v1/asks/open", { asks, count: asks.length }));
      }
      return Response.json({ code: "UNEXPECTED_ROUTE", error: target.pathname }, { status: 400 });
    },
  });
});
afterEach(() => server?.stop(true));

async function run(
  flags: readonly string[] = [],
  options: { host?: "omp" | "claude" } = {}
): Promise<{ code: number; stdout: string; stderr: string }> {
  const child = Bun.spawn([bun, ENTRY, "next-issue", ...flags], {
    cwd: home,
    env: {
      ...bunCacheOff,
      HOME: home,
      XDG_CONFIG_HOME: join(home, "config"),
      PATH: process.env["PATH"] ?? "",
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: home,
      DISPATCH_HOST: options.host ?? "omp",
      DISPATCH_SESSION_ID: SESSION,
      CLAUDE_CODE_SESSION_ID: SESSION,
    },
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const [code, stdout, stderr] = await settled(
      "the dispatch process's exit and output",
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return { code, stdout, stderr };
  } finally {
    if (child.exitCode === null) child.kill();
    await child.exited;
  }
}

function rankRequests(): RecordedRequest[] {
  return requests.filter(({ query }) => query["sort"] === "delivery_rank");
}

function expectRankRequest(keys: string[]): void {
  expect(rankRequests()).toEqual([
    {
      method: "GET",
      path: LIST,
      query: { key: keys.at(-1) as string, sort: "delivery_rank", limit: "250" },
      keys,
    },
  ]);
}

describe("dispatch next-issue through the real CLI", () => {
  test("uses the server order and leaves out issues that wait on an ask or a blocker", async () => {
    issues = [
      listed("CORE-1"),
      listed("CORE-2", { open_asks: 9 }),
      listed("CORE-3", { eligible: false, blocked_by: ["OTHER-1"] }),
      listed("CORE-4"),
      listed("CORE-5", { blocked_by: ["OTHER-2"] }),
      listed("CORE-6", { eligible: false }),
    ];
    asks = [
      openAsk("CORE-4"),
      {
        ...openAsk("CORE-1"),
        owner: { document: { project: "CORE", slug: "runbook", name: "Runbook" } },
      },
    ];
    order = ["CORE-5", "CORE-2", "CORE-1"];

    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(0);
    expect(result.stdout.trim().split("\n")).toEqual(order);
    expectRankRequest(["CORE-1", "CORE-2", "CORE-5"]);
    expect(
      requests
        .filter(({ query }) => query["sort"] !== "delivery_rank")
        .map(({ path, query }) => ({ path, query }))
    ).toEqual([
      { path: LIST, query: { project: "CORE", status: "todo", sort: "created", limit: "200" } },
      { path: "/api/v1/asks/open", query: { project: "CORE" } },
    ]);
  });

  test("--json prints the complete answer without host truncation", async () => {
    order = Array.from({ length: 250 }, (_, at) => `CORE-${at + 1}`);
    issues = order.map((key) => listed(key));
    const result = await run(["--project", "CORE", "--json"], { host: "claude" });
    expect(result.code).toBe(0);
    expect(result.stdout).toBe(`${JSON.stringify(printed(order), null, 2)}\n`);
    expectRankRequest(order);
  });

  test.each([false, true])(
    "an unread answer exits 1 with its code and reason, json=%j",
    async (json) => {
      order = [];
      const result = await run(["--project", "CORE", ...(json ? ["--json"] : [])]);
      expect(result.code).toBe(1);
      expect(result.stdout).toContain("RANK_INPUT_MISSING");
      expect(result.stdout).toContain("one or more requested issues were not found");
      if (json) {
        expect(JSON.parse(result.stdout)).toEqual({
          unread: {
            code: "RANK_INPUT_MISSING",
            reason: "one or more requested issues were not found",
          },
          read_at: AT,
        });
      }
      expectRankRequest(["CORE-1"]);
    }
  );

  test.each([false, true])("no candidates exit 0 without a rank request, json=%j", async (json) => {
    asks = [openAsk("CORE-1")];
    const result = await run(["--project", "CORE", ...(json ? ["--json"] : [])]);
    expect(result.code).toBe(0);
    expect(json ? result.stderr : result.stdout).toContain("No todo issue in CORE");
    if (json) expect(JSON.parse(result.stdout)).toEqual({ order: [] });
    expect(rankRequests()).toEqual([]);
    expect(requests.map((request) => request.path)).toEqual([LIST, "/api/v1/asks/open"]);
  });

  test("an empty todo listing exits 0 and reads the project asks once", async () => {
    issues = [];
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(0);
    expect(result.stdout).toContain("No todo issue in CORE");
    expect(requests.map((request) => request.path)).toEqual([LIST, DOCUMENTS, "/api/v1/asks/open"]);
  });

  test.each([false, true])(
    "a project that the caller does not see is refused, json=%j",
    async (json) => {
      issues = [];
      projectSeen = false;
      const result = await run(["--project", "CORE", ...(json ? ["--json"] : [])]);
      expect(result.code).toBe(1);
      expect(result.stdout).toBe("PROJECT_NOT_FOUND: project not found\n");
      expect(requests.map((request) => request.path)).toEqual([LIST, DOCUMENTS]);
    }
  );

  test.each([
    { seen: true, code: 0, says: "No todo issue in CORE" },
    { seen: false, code: 1, says: "PROJECT_NOT_FOUND: project not found" },
  ])(
    "an empty listing does not read the list of projects, project seen=$seen",
    async ({ seen, code, says }) => {
      issues = [];
      projectSeen = seen;
      failures.set(PROJECTS, {
        status: 403,
        body: {
          code: DISPATCH_AS_OF_TOKEN_NOT_SERVED,
          error:
            "this token reads Dispatch as of a past time; GET /api/v2/projects holds no past answer",
        },
      });
      const result = await run(["--project", "CORE"]);
      expect(result.code).toBe(code);
      expect(result.stdout).toContain(says);
    }
  );

  test("2001 ready issues are ranked 250 to a list, and the lists merge into one order", async () => {
    issues = Array.from({ length: 2001 }, (_, at) => listed(`CORE-${at + 1}`));
    const keys = issues.map(({ key }) => key);
    order = [...keys.slice(1000), ...keys.slice(0, 1000)].reverse();
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(0);
    expect(result.stdout.trim().split("\n")).toEqual(order);
    expect(rankRequests().map((request) => request.keys)).toEqual(
      Array.from({ length: 9 }, (_, list) => keys.slice(250 * list, 250 * (list + 1)))
    );
  });

  test("a list on which too many issues wait keeps Dispatch's refusal", async () => {
    refusal = {
      status: 400,
      body: { code: "CAP_EXCEEDED", error: "at most 5000 issues wait on such a list" },
    };
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(1);
    expect(result.stdout).toBe("CAP_EXCEEDED: at most 5000 issues wait on such a list\n");
    expectRankRequest(["CORE-1"]);
  });

  test.each(["/api/v1/asks/open", LIST])("a refusal from %s stops the read", async (path) => {
    failures.set(path, {
      status: 404,
      body: { code: "NOT_FOUND", error: "The issue is not readable." },
    });
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("NOT_FOUND");
    expect(result.stdout).toContain("The issue is not readable.");
    expect(rankRequests()).toEqual([]);
  });

  test("finds an issue that changes places with another between the pages of the list", async () => {
    issues = Array.from({ length: 201 }, (_, at) =>
      listed(`CORE-${at + 1}`, { eligible: at === 200 })
    );
    order = ["CORE-201"];
    afterListPage = () => {
      afterListPage = undefined;
      issues = [...issues.slice(200), ...issues.slice(1, 200), ...issues.slice(0, 1)];
    };
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(0);
    expectRankRequest(["CORE-201"]);
    expect(requests.filter(({ query }) => query["sort"] === "created")).toHaveLength(2);
  });

  test("a rank 503 is waited out as any read and then refused, with no write advice", async () => {
    refusal = {
      status: 503,
      body: { code: "DATABASE_BUSY", error: "The database is busy." },
    };
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("DATABASE_BUSY");
    expect(result.stdout).toContain("The database is busy.");
    expect(result.stdout + result.stderr).not.toMatch(
      /unsettled|write|committed|check whether|taken effect/i
    );
    expect(rankRequests().map(({ method, keys }) => ({ method, keys }))).toEqual(
      Array.from({ length: 3 }, () => ({ method: "GET", keys: ["CORE-1"] }))
    );
  });

  test.each([
    { name: "missing project", flags: [] },
    { name: "invalid project", flags: ["--project", "core"] },
  ])("$name exits 2 before a request", async ({ flags }) => {
    const result = await run(flags);
    expect(result.code).toBe(2);
    expect(requests).toEqual([]);
  });
});
