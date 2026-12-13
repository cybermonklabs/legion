import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { join, resolve } from "node:path";
import { IDEMPOTENCY_KEY_HEADER, type IssueSummary, type OpenAsk } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { readStandinBody } from "@legion/test-fixtures/standin-body";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { routeAnswer } from "../../test/route-answers";
import { selfOwner, writeAskgateRecord } from "../askgate-marker";
import { AT, issueBody, UUID } from "./dispatch-command-surface-responses";

const bun = hostTool("bun") ?? "bun";
const ENTRY = resolve(import.meta.dir, "../../bin/dispatch.ts");
const ROUTE = "/api/v1/delivery-rank";
const SESSION = "next-issue-session";
const TOKEN = fixtureSecret("dsp");
const makeDirectory = temporaryDirectories("dispatch-next-issue");

interface RecordedRequest {
  method: string;
  path: string;
  query: Record<string, string>;
  body: Record<string, unknown>;
  contentType: string | null;
  idempotencyKey: string | null;
}

let home: string;
let markers: string;
let server: Bun.Server<undefined>;
let requests: RecordedRequest[];
let issues: IssueSummary[];
let asks: OpenAsk[];
let blockers: Map<string, string>;
let failures: Map<string, { status: number; body: unknown }>;
let answer: unknown;
let status: number;

function summary(key: string, priority = 1, rank = "a", blockedBy: string[] = []): IssueSummary {
  return {
    ...issueBody(key),
    priority,
    resolved_priority: priority,
    priority_from: null,
    rank,
    blocked_by: blockedBy,
    needs: blockedBy,
    open_asks: 0,
    route_status_reason: null,
  };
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

function ranked(keys: string[]): unknown {
  return routeAnswer("POST /api/v1/delivery-rank", {
    order: keys.map((issue) => ({
      issue,
      inherits: false,
      rank_chain: [],
      rank_inputs: [],
      done_boundary: [],
    })),
    stack_lending: [],
    read_at: AT,
  });
}

beforeEach(() => {
  requireHostTools("bun");
  home = makeDirectory();
  const owner = selfOwner(home);
  writeAskgateRecord(join(home, "sessions", SESSION), owner, "block");
  markers = join(owner.store, "markers");
  requests = [];
  issues = [summary("CORE-1")];
  asks = [];
  blockers = new Map();
  failures = new Map();
  answer = ranked(["CORE-1"]);
  status = 200;
  server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async (request: Request) => {
      const target = new URL(request.url);
      const read = await readStandinBody(request);
      if (read.refusal !== undefined) return read.refusal;
      requests.push({
        method: request.method,
        path: target.pathname,
        query: Object.fromEntries(target.searchParams),
        body: read.body,
        contentType: request.headers.get("content-type"),
        idempotencyKey: request.headers.get(IDEMPOTENCY_KEY_HEADER),
      });
      const failure = failures.get(target.pathname);
      if (failure !== undefined) return Response.json(failure.body, { status: failure.status });
      if (request.method === "GET" && target.pathname === "/api/v1/issues") {
        return Response.json(issues);
      }
      if (request.method === "GET" && target.pathname === "/api/v1/asks/open") {
        return Response.json(routeAnswer("GET /api/v1/asks/open", { asks, count: asks.length }));
      }
      if (request.method === "GET" && target.pathname.startsWith("/api/v1/issues/")) {
        const key = target.pathname.slice("/api/v1/issues/".length);
        const blockerStatus = blockers.get(key);
        if (blockerStatus !== undefined) {
          return Response.json({ ...issueBody(key), status: blockerStatus });
        }
      }
      if (request.method === "POST" && target.pathname === ROUTE) {
        return Response.json(answer, { status });
      }
      return Response.json({ code: "UNEXPECTED_ROUTE", error: target.pathname }, { status: 400 });
    },
  });
});
afterEach(() => server?.stop(true));

async function run(
  flags: readonly string[] = [],
  options: { command?: string; host?: "omp" | "claude" } = {}
): Promise<{ code: number; stdout: string; stderr: string }> {
  const child = Bun.spawn([bun, ENTRY, options.command ?? "next-issue", ...flags], {
    cwd: home,
    env: {
      ...bunCacheOff,
      HOME: home,
      XDG_CONFIG_HOME: join(home, "config"),
      PATH: process.env.PATH ?? "",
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
  return requests.filter((request) => request.path === ROUTE);
}

function expectRankRequest(keys: string[]): void {
  expect(rankRequests()).toEqual([
    {
      method: "POST",
      path: ROUTE,
      query: {},
      body: { issues: keys },
      contentType: "application/json",
      idempotencyKey: null,
    },
  ]);
}

describe("dispatch next-issue through the real CLI with block-mode AskGate", () => {
  test("uses the server order, excludes waiting issues, and reads each missing blocker once without a marker", async () => {
    const gated = await run(["--issue", "CORE-1", "--body", "This needs review."], {
      command: "message",
    });
    expect(gated.code).toBe(1);
    expect(gated.stdout).toContain("AskGate");
    expect(requests).toEqual([]);
    expect(readdirSync(markers)).toEqual([]);

    issues = [
      summary("CORE-1", 3, "a"),
      { ...summary("CORE-2", 0, "b"), open_asks: 9 },
      summary("CORE-3", 1, "c", ["OTHER-1"]),
      summary("CORE-4", 0, "d"),
      summary("CORE-5", 2, "e", ["OTHER-2"]),
      summary("CORE-6", 1, "f", ["OTHER-1"]),
      summary("CORE-7", 3, "g", ["CORE-1"]),
      summary("CORE-8", 1, "h", ["CORE-9", "OTHER-2"]),
      summary("CORE-10", 2, "i", ["CORE-9"]),
    ];
    asks = [
      openAsk("CORE-4"),
      {
        ...openAsk("CORE-1"),
        owner: { document: { project: "CORE", slug: "runbook", name: "Runbook" } },
      },
    ];
    blockers = new Map([
      ["OTHER-1", "testing"],
      ["OTHER-2", "done"],
      ["CORE-9", "done"],
    ]);
    const order = ["CORE-8", "CORE-5", "CORE-2", "CORE-10", "CORE-1"];
    answer = ranked(order);

    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(0);
    expect(result.stdout.trim().split("\n")).toEqual(order);
    expectRankRequest(["CORE-1", "CORE-2", "CORE-5", "CORE-8", "CORE-10"]);
    expect(
      requests
        .filter((request) => request.method === "GET")
        .map(({ path, query }) => ({ path, query }))
    ).toEqual([
      { path: "/api/v1/issues", query: { project: "CORE", status: "todo" } },
      { path: "/api/v1/asks/open", query: { project: "CORE" } },
      { path: "/api/v1/issues/OTHER-1", query: { referenced_by_count: "none" } },
      { path: "/api/v1/issues/OTHER-2", query: { referenced_by_count: "none" } },
      { path: "/api/v1/issues/CORE-9", query: { referenced_by_count: "none" } },
    ]);
    expect(readdirSync(markers)).toEqual([]);
  });

  test("--json prints the complete answer, including future fields, without host truncation", async () => {
    answer = { ...(ranked(["CORE-1"]) as object), future: { text: "x".repeat(30_000) } };
    const result = await run(["--project", "CORE", "--json"], { host: "claude" });
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRankRequest(["CORE-1"]);
    expect(readdirSync(markers)).toEqual([]);
  });

  test.each([false, true])(
    "an unread answer exits 1 with its code and reason, json=%s",
    async (json) => {
      answer = {
        unread: { code: "RANK_INPUT_MISSING", reason: "A requested issue is missing." },
        read_at: AT,
        future: { keep: true },
      };
      const result = await run(["--project", "CORE", ...(json ? ["--json"] : [])]);
      expect(result.code).toBe(1);
      expect(result.stdout).toContain("RANK_INPUT_MISSING");
      expect(result.stdout).toContain("A requested issue is missing.");
      if (json) expect(JSON.parse(result.stdout)).toEqual(answer);
      expectRankRequest(["CORE-1"]);
    }
  );

  test.each([false, true])("no candidates exit 0 without a rank request, json=%s", async (json) => {
    asks = [openAsk("CORE-1")];
    const result = await run(["--project", "CORE", ...(json ? ["--json"] : [])]);
    expect(result.code).toBe(0);
    expect(json ? result.stderr : result.stdout).toContain("No todo issue in CORE");
    if (json) expect(JSON.parse(result.stdout)).toEqual({ order: [] });
    expect(rankRequests()).toEqual([]);
    expect(requests.map((request) => request.path)).toEqual([
      "/api/v1/issues",
      "/api/v1/asks/open",
    ]);
  });

  test("an empty todo listing exits 0 and reads the project asks once", async () => {
    issues = [];
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(0);
    expect(result.stdout).toContain("No todo issue in CORE");
    expect(requests.map((request) => request.path)).toEqual([
      "/api/v1/issues",
      "/api/v1/asks/open",
    ]);
  });

  test("more than 2000 candidates reach the server in one request and preserve its refusal", async () => {
    issues = Array.from({ length: 2001 }, (_, index) => summary(`CORE-${index + 1}`));
    status = 400;
    answer = {
      code: "CAP_EXCEEDED",
      error: "issues has 2001 entries, which exceeds the limit of 2000",
    };
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("CAP_EXCEEDED");
    expect(result.stdout).toContain("issues has 2001 entries, which exceeds the limit of 2000");
    expectRankRequest(issues.map((issue) => issue.key));
  });

  test.each(["/api/v1/asks/open", "/api/v1/issues/OTHER-1"])(
    "a refusal from %s stops the read",
    async (path) => {
      issues = [summary("CORE-1", 1, "a", ["OTHER-1"])];
      failures.set(path, {
        status: 404,
        body: { code: "NOT_FOUND", error: "The issue is not readable." },
      });
      const result = await run(["--project", "CORE"]);
      expect(result.code).toBe(1);
      expect(result.stdout).toContain("NOT_FOUND");
      expect(result.stdout).toContain("The issue is not readable.");
      expect(rankRequests()).toEqual([]);
    }
  );

  test("a rank 503 stays a read refusal with no write advice or extra POST", async () => {
    status = 503;
    answer = { code: "DATABASE_BUSY", error: "The database is busy." };
    const result = await run(["--project", "CORE"]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("DATABASE_BUSY");
    expect(result.stdout).toContain("The database is busy.");
    expect(result.stdout + result.stderr).not.toMatch(
      /unsettled|write|committed|check whether|taken effect/i
    );
    expectRankRequest(["CORE-1"]);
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
