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

const bun = hostTool("bun") ?? "bun";
const ENTRY = resolve(import.meta.dir, "../../bin/dispatch.ts");
const ROUTE = "/api/v1/projects/CORE/delivery-rank";
const ACROSS_ROUTE = "/api/v1/delivery-rank";
const OPERATION = "POST /api/v1/projects/{key}/delivery-rank";
const ACROSS_OPERATION = "POST /api/v1/delivery-rank";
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
const ACROSS_INPUT = { issues: ["CORE-1", "OPS-2"] };
const PROJECT_ANSWER = routeAnswer(OPERATION, {
  project: "CORE",
  rank_order: "board_rank_alone",
  bands: [{ band: "all", returned: ["CORE-2", "CORE-1"], starting: ["CORE-3"] }],
  first: "CORE-3",
  holders: [{ issue: "CORE-9", below_first: true }],
  read_set: { projects: { CORE: 12 }, issues: { "CORE-1": 3, "CORE-2": 5 } },
  hidden_inputs: false,
  read_at: AT,
});
const ACROSS_ANSWER = routeAnswer(ACROSS_OPERATION, {
  order: ACROSS_INPUT.issues.map((issue) => ({
    issue,
    inherits: false,
    rank_chain: [],
    rank_inputs: [],
    done_boundary: [],
  })),
  stack_lending: [],
  read_at: AT,
});
const FORMS = [
  {
    name: "project",
    flags: ["--project", "CORE"],
    path: ROUTE,
    body: INPUT,
    answer: PROJECT_ANSWER,
    invalid: { returned: ["not a key", "not a key"], starting: [], waiting: ["elsewhere"] },
  },
  {
    name: "across",
    flags: [],
    path: ACROSS_ROUTE,
    body: ACROSS_INPUT,
    answer: ACROSS_ANSWER,
    invalid: { issues: ["not a key", "not a key"] },
  },
];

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
let route: string;

beforeEach(() => {
  requireHostTools("bun");
  home = makeDirectory();
  const owner = selfOwner(home);
  writeAskgateRecord(join(home, "sessions", SESSION), owner, "block");
  markers = join(owner.store, "markers");
  requests = [];
  status = 200;
  route = ROUTE;
  answer = PROJECT_ANSWER;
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
      if (request.method !== "POST" || path !== route) {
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
    { method: "POST", path: route, body, contentType: "application/json", idempotencyKey: null },
  ]);
}

describe("dispatch delivery-rank through the real CLI with block-mode AskGate", () => {
  test.each(FORMS)("$name prints complete JSON without a marker", async (form) => {
    const { flags, path, body } = form;
    route = path;
    // A gated command proves the live block record is enforced, not merely present on disk.
    const gated = await run(["message", "--issue", "CORE-1", "--body", "This needs review."]);
    expect(gated.code).toBe(1);
    expect(gated.stdout).toContain("AskGate");
    expect(requests).toEqual([]);
    expect(readdirSync(markers)).toEqual([]);

    // A later server may add fields at any depth. The CLI must not discard them.
    answer = { ...form.answer, future: { nested: ["kept", { value: 7 }] } };
    const result = await run(["delivery-rank", ...flags, "--body-json", JSON.stringify(body)]);
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRequest(body);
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

  test.each(FORMS)("$name keeps a long JSON answer complete", async (form) => {
    const { flags, path, body } = form;
    route = path;
    answer = { ...form.answer, future: { text: "x".repeat(30_000) } };
    const result = await run(["delivery-rank", ...flags, "--body-json", JSON.stringify(body)], {
      host: "claude",
    });
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRequest(body);
  });

  test.each(FORMS)("$name leaves key validation to Dispatch", async (form) => {
    const { flags, path, invalid: body } = form;
    route = path;
    status = 400;
    answer = { code: "INVALID_DELIVERY_RANK", error: "The rank request contains an invalid key." };
    const result = await run(["delivery-rank", ...flags, "--body-json", JSON.stringify(body)]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("INVALID_DELIVERY_RANK");
    expectRequest(body);
  });

  test.each(FORMS)("$name returns a 503 without retry or write advice", async (form) => {
    const { flags, path, body } = form;
    route = path;
    status = 503;
    answer = { code: "DATABASE_BUSY", error: "The database is busy." };
    const result = await run(["delivery-rank", ...flags, "--body-json", JSON.stringify(body)]);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("DATABASE_BUSY");
    expect(result.stdout).toContain("The database is busy.");
    expect(result.stdout + result.stderr).not.toMatch(
      /unsettled|write|committed|check whether|taken effect/i
    );
    expectRequest(body);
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
    ["mixed project and issues", '{"returned":[],"starting":[],"issues":["CORE-1"]}'],
  ])("%s exits 2 before any request", async (_name, body) => {
    const result = await run(["delivery-rank", "--project", "CORE", "--body-json", body]);
    expect(result.code).toBe(2);
    expect(requests).toEqual([]);
  });

  test.each([
    ["project arrays without project", ["--body-json", '{"returned":[],"starting":[]}']],
    ["missing issues", ["--body-json", "{}"]],
    ["non-array issues", ["--body-json", '{"issues":"CORE-1"}']],
    ["non-string issues", ["--body-json", '{"issues":["CORE-1",1]}']],
    ["unknown across-form field", ["--body-json", '{"issues":["CORE-1"],"extra":[]}']],
    ["mixed returned", ["--body-json", '{"issues":["CORE-1"],"returned":[]}']],
    ["mixed starting", ["--body-json", '{"issues":["CORE-1"],"starting":[]}']],
    ["mixed holding", ["--body-json", '{"issues":["CORE-1"],"holding":[]}']],
    ["mixed waiting", ["--body-json", '{"issues":["CORE-1"],"waiting":[]}']],
    ["project with only issues", ["--project", "CORE", "--body-json", '{"issues":["CORE-1"]}']],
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
