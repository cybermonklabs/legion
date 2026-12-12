import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readdirSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { routeAnswer } from "../../test/route-answers";
import { selfOwner, writeAskgateRecord } from "../askgate-marker";
import { saveWritingRulesSettings } from "../dispatch-session-state";

const bun = hostTool("bun") ?? "bun";
const ENTRY = resolve(import.meta.dir, "../../bin/dispatch.ts");
const ROUTE = "/api/v1/projects/CORE/delivery-rank";
const OPERATION = "POST /api/v1/projects/{key}/delivery-rank";
const SESSION = "delivery-rank-session";
const AT = "2026-12-08T00:00:00Z";
const TOKEN = fixtureSecret("dsp");
const makeDirectory = temporaryDirectories("dispatch-delivery-rank");
const INPUT = {
  returned: ["CORE-2", "CORE-1"],
  starting: ["CORE-3"],
  holding: ["CORE-9"],
  waiting: ["CORE-3"],
};

interface RecordedRequest {
  method: string;
  path: string;
  body: unknown;
  contentType: string | null;
  idempotencyKey: string | null;
}

let home: string;
let markers: string;
let server: Bun.Server<undefined>;
let requests: RecordedRequest[];
let answer: unknown;
let status: number;

beforeEach(() => {
  requireHostTools("bun");
  home = makeDirectory();
  const owner = selfOwner(home);
  writeAskgateRecord(join(home, "sessions", SESSION), owner, "block");
  saveWritingRulesSettings(join(home, "sessions", SESSION), {
    readAt: new Date().toISOString(),
    refusal: false,
  });
  markers = join(owner.store, "markers");
  requests = [];
  status = 200;
  answer = routeAnswer(OPERATION, {
    project: "CORE",
    rank_order: "priority_first",
    bands: [{ band: "P1", returned: ["CORE-2", "CORE-1"], starting: ["CORE-3"] }],
    first: "CORE-3",
    holders: [{ issue: "CORE-9", below_first: true }],
    read_set: { projects: { CORE: 12 }, issues: { "CORE-1": 3, "CORE-2": 5 } },
    hidden_inputs: true,
    read_at: AT,
  });
  server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request: Request) => {
      const path = new URL(request.url).pathname;
      const text = await request.text();
      requests.push({
        method: request.method,
        path,
        body: text === "" ? null : JSON.parse(text),
        contentType: request.headers.get("content-type"),
        idempotencyKey: request.headers.get(IDEMPOTENCY_KEY_HEADER),
      });
      if (request.method !== "POST" || path !== ROUTE) {
        return Response.json({ code: "UNEXPECTED_ROUTE", error: path }, { status: 400 });
      }
      return Response.json(answer, { status });
    },
  });
});
afterEach(() => server?.stop(true));

async function run(
  argv: readonly string[],
  options: { stdin?: string; host?: "omp" | "claude" } = {}
): Promise<{ code: number; stdout: string; stderr: string }> {
  const child = Bun.spawn([bun, ENTRY, ...argv], {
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
    stdin: options.stdin === undefined ? "ignore" : new Blob([options.stdin]),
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

function expectRequest(body: unknown): void {
  expect(requests).toEqual([
    { method: "POST", path: ROUTE, body, contentType: "application/json", idempotencyKey: null },
  ]);
}

describe("dispatch delivery-rank through the real CLI with block-mode AskGate", () => {
  test("inline JSON sends the exact body and prints the complete decision without a marker", async () => {
    // A gated command proves the live block record is enforced, not merely present on disk.
    const gated = await run(["message", "--issue", "CORE-1", "--body", "This needs review."]);
    expect(gated.code).toBe(1);
    expect(gated.stdout).toContain("AskGate");
    expect(requests).toEqual([]);
    expect(readdirSync(markers)).toEqual([]);

    // A later server may add fields at any depth. The CLI must not discard them.
    answer = { ...(answer as Record<string, unknown>), future: { nested: ["kept", { value: 7 }] } };
    const result = await run([
      "delivery-rank",
      "--project",
      "CORE",
      "--body-json",
      JSON.stringify(INPUT),
    ]);
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRequest(INPUT);
    expect(readdirSync(markers)).toEqual([]);
  });

  test("a JSON file sends required arrays alone and preserves an unread answer", async () => {
    const body = { returned: [], starting: ["CORE-3"] };
    const file = join(home, "rank.json");
    writeFileSync(file, JSON.stringify(body));
    answer = {
      project: "CORE",
      unread: { code: "RANK_INPUT_MISSING", reason: "A requested issue is missing.", future: 9 },
      read_at: AT,
      future: { keep: true },
    };
    const result = await run(["delivery-rank", "--project", "CORE", "--body-json-file", file]);
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRequest(body);
  });

  test("--body-json-file - reads JSON from stdin", async () => {
    const result = await run(["delivery-rank", "--project", "CORE", "--body-json-file", "-"], {
      stdin: JSON.stringify(INPUT),
    });
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRequest(INPUT);
  });

  test("a long answer stays complete JSON on a host that normally cuts long output", async () => {
    answer = { ...(answer as Record<string, unknown>), future: { text: "x".repeat(30_000) } };
    const result = await run(
      ["delivery-rank", "--project", "CORE", "--body-json", JSON.stringify(INPUT)],
      { host: "claude" }
    );
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRequest(INPUT);
  });

  test("Dispatch checks rank semantics, and its refusal prints the code and exits 1", async () => {
    const body = { returned: ["not a key", "not a key"], starting: [], waiting: ["elsewhere"] };
    status = 400;
    answer = { code: "INVALID_DELIVERY_RANK", error: "The rank request contains an invalid key." };
    const result = await run([
      "delivery-rank",
      "--project",
      "CORE",
      "--body-json",
      JSON.stringify(body),
    ]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("INVALID_DELIVERY_RANK");
    expectRequest(body);
  });

  test("a real 503 DATABASE_BUSY preserves its code and exits 1 without write advice", async () => {
    status = 503;
    answer = { code: "DATABASE_BUSY", error: "The database is busy." };
    const result = await run([
      "delivery-rank",
      "--project",
      "CORE",
      "--body-json",
      JSON.stringify(INPUT),
    ]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("DATABASE_BUSY");
    expect(result.stdout).toContain("The database is busy.");
    expect(result.stdout + result.stderr).not.toMatch(
      /unsettled|write|committed|check whether|taken effect/i
    );
    expectRequest(INPUT);
  });

  test.each([
    ["malformed JSON", "{"],
    ["null body", "null"],
    ["array body", "[]"],
    ["missing arrays", "{}"],
    ["missing starting", '{"returned":[]}'],
    ["missing returned", '{"starting":[]}'],
    ["non-array returned", '{"returned":"CORE-1","starting":[]}'],
    ["non-string item", '{"returned":[1],"starting":[]}'],
    ["non-array holding", '{"returned":[],"starting":[],"holding":null}'],
    ["non-string waiting", '{"returned":[],"starting":[],"waiting":[false]}'],
    ["unknown key", '{"returned":[],"starting":[],"wating":[]}'],
  ])("%s exits 2 before any request", async (_name, body) => {
    const result = await run(["delivery-rank", "--project", "CORE", "--body-json", body]);
    expect(result.code).toBe(2);
    expect(requests).toEqual([]);
  });

  test.each([
    ["missing project", ["--body-json", '{"returned":[],"starting":[]}']],
    ["missing body", ["--project", "CORE"]],
    ["invalid project", ["--project", "core", "--body-json", '{"returned":[],"starting":[]}']],
  ] as const)("%s exits 2 before any request", async (_name, flags) => {
    const result = await run(["delivery-rank", ...flags]);
    expect(result.code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("a malformed JSON file exits 2 before any request", async () => {
    const file = join(home, "broken.json");
    writeFileSync(file, "{");
    const result = await run(["delivery-rank", "--project", "CORE", "--body-json-file", file]);
    expect(result.code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("raw dispatch api still refuses this POST and names dispatch delivery-rank", async () => {
    const result = await run([
      "api",
      "--path",
      ROUTE,
      "--method",
      "POST",
      "--body",
      JSON.stringify(INPUT),
    ]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("AskGate");
    expect(result.stdout).toContain("dispatch delivery-rank");
    expect(requests).toEqual([]);
  });
});
