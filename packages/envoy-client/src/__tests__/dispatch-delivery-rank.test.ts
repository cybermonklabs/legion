import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { DISPATCH_SOURCE_ENTRY, dispatchEntry } from "../../test/dispatch-entry";
import { routeAnswer } from "../../test/route-answers";

const bun = hostTool("bun") ?? "bun";
const ENTRY = dispatchEntry();
const ROUTE = "/api/v2/projects/CORE/delivery-rank";
const LIST = "/api/v2/issues";
const OPERATION = "POST /api/v2/projects/{key}/delivery-rank";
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
const lent = (issue: string, number: number) => ({
  issue,
  pull_request: { repository: "acme/widgets", number },
  lender: "CORE-9",
  lender_pull_request: { repository: "acme/widgets", number: 9 },
  stack: { repository: "acme/widgets", number: 4, trunk: "main" },
  pass_at: AT,
});
const OWN_RANK = { inherits: false, rank_chain: [], rank_inputs: [], done_boundary: [] };
const BORROWED_RANK = {
  inherits: true,
  rank_source: "CORE-9",
  rank_chain: [{ issue: "CORE-9", blocked_by: "OPS-2" }],
  rank_inputs: ["CORE-9"],
  done_boundary: ["CORE-7"],
};
const RANKED = [
  {
    key: "OPS-2",
    delivery_rank: { sort_key: "b 1", ...BORROWED_RANK, stack_lending: [lent("OPS-2", 5)] },
  },
  {
    key: "CORE-1",
    delivery_rank: {
      sort_key: "a 1",
      ...OWN_RANK,
      future: { nested: ["kept", { value: 7 }] },
      stack_lending: [],
    },
  },
  {
    key: "CORE-10",
    delivery_rank: {
      sort_key: "a 0",
      ...OWN_RANK,
      stack_lending: [lent("CORE-10", 7), lent("CORE-10", 6)],
    },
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
let server: Bun.Server<undefined>;
let requests: RecordedRequest[];
let answer: unknown;
let status: number;
let lists: URLSearchParams[];
let held: readonly { readonly key: string; readonly delivery_rank: object }[];

beforeEach(() => {
  requireHostTools("bun");
  home = makeDirectory();
  requests = [];
  status = 200;
  lists = [];
  held = RANKED;
  answer = PROJECT_ANSWER;
  server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request: Request) => {
      const { pathname: path, searchParams } = new URL(request.url);
      if (request.method === "GET" && path === LIST) {
        lists.push(searchParams);
        const asked = searchParams.getAll("key");
        const items = held.filter(({ key }) => asked.includes(key));
        return Response.json({
          items,
          total: items.length,
          limit: 250,
          offset: 0,
          next: null,
          read_at: `2026-12-08T00:00:0${lists.length}Z`,
        });
      }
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
  options: { stdin?: string; host?: "omp" | "claude"; fromSource?: true } = {}
): Promise<{ code: number; stdout: string; stderr: string }> {
  const child = Bun.spawn([bun, options.fromSource ? DISPATCH_SOURCE_ENTRY : ENTRY, ...argv], {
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

describe("dispatch delivery-rank through the real CLI", () => {
  const acrossProjects = (issues: readonly string[], host: "omp" | "claude" = "omp") =>
    run(["delivery-rank", "--body-json", JSON.stringify({ issues })], { host });

  test("with --project it sends the exact body and prints complete JSON", async () => {
    answer = { ...PROJECT_ANSWER, future: { nested: ["kept", { value: 7 }] } };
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
  });

  test("across projects it reads one list of the keys and prints the order, highest first", async () => {
    const result = await acrossProjects(["OPS-2", "CORE-1", "CORE-10"]);
    expect(result.code).toBe(0);
    const ranked = {
      order: [
        { issue: "CORE-10", ...OWN_RANK },
        { issue: "CORE-1", ...OWN_RANK, future: { nested: ["kept", { value: 7 }] } },
        { issue: "OPS-2", ...BORROWED_RANK },
      ],
      stack_lending: [lent("CORE-10", 7), lent("CORE-10", 6), lent("OPS-2", 5)],
      read_at: "2026-12-08T00:00:01Z",
    };
    expect(result.stdout).toBe(`${JSON.stringify(ranked, null, 2)}\n`);
    expect(requests).toEqual([]);
    expect(lists.map(String)).toEqual([
      "key=OPS-2&key=CORE-1&key=CORE-10&sort=delivery_rank&limit=250",
    ]);
  });

  test("across projects more keys than one list takes are read in several, with the first one's time", async () => {
    const keys = Array.from({ length: 251 }, (_, at) => `CORE-${at + 1}`);
    held = keys.map((key, at) => ({
      key,
      delivery_rank: { sort_key: String(999 - at), ...OWN_RANK, stack_lending: [] },
    }));
    const result = await acrossProjects(keys, "claude");
    expect(result.code).toBe(0);
    const { order, read_at } = JSON.parse(result.stdout);
    expect(order.map(({ issue }: { issue: string }) => issue)).toEqual([...keys].reverse());
    expect(read_at).toBe("2026-12-08T00:00:01Z");
    expect(lists.map((list) => list.getAll("key"))).toEqual([keys.slice(0, 250), keys.slice(250)]);
  });

  test("across projects no key ranks nothing, and its list names a blank key", async () => {
    const result = await acrossProjects([]);
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual({
      order: [],
      stack_lending: [],
      read_at: "2026-12-08T00:00:01Z",
    });
    expect(lists.map(String)).toEqual(["key=&sort=delivery_rank&limit=250"]);
  });

  test("across projects a key that Dispatch does not list leaves the order unread", async () => {
    const result = await acrossProjects(["CORE-1", "CORE-404"]);
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual({
      unread: { code: "RANK_INPUT_MISSING", reason: "one or more requested issues were not found" },
      read_at: "2026-12-08T00:00:01Z",
    });
  });

  test.each([
    [["CORE-1", "not a key"], '"not a key" is not an issue key'],
    [["CORE-1", "CORE-1"], "an issue key occurs more than once in issues"],
  ])("across projects %j is refused before a request", async (issues, reason) => {
    const result = await acrossProjects(issues);
    expect(result.code).toBe(1);
    expect(result.stdout).toBe(`INVALID_BODY: ${reason}\n`);
    expect(lists).toEqual([]);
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
    const result = await run(["delivery-rank", "--project", "CORE", "--body-json-file", file], {
      fromSource: true,
    });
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

  test("with --project it keeps a long JSON answer complete", async () => {
    answer = { ...PROJECT_ANSWER, future: { text: "x".repeat(30_000) } };
    const result = await run(
      ["delivery-rank", "--project", "CORE", "--body-json", JSON.stringify(INPUT)],
      { host: "claude" }
    );
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expectRequest(INPUT);
  });

  test("with --project it leaves key validation to Dispatch", async () => {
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
});
