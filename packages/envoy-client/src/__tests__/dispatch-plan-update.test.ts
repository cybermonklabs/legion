import { afterAll, beforeAll, beforeEach, expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER, IDEMPOTENCY_REPLAYED_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { DispatchClient } from "../dispatch-http";

const ISSUE = "PLAN-1";
const ROOT = `/api/v2/issues/${ISSUE}`;
const KEY = "plan-check-in-first";
const TOKEN = fixtureSecret("dsp");
const NOTE = "Reviewed the draft and handed off the release.";
const UPDATE = ["plan-update", "--issue", ISSUE, "--note", NOTE];
const CHANGES = [
  { item_id: "item-0", revision: 1, state: "done", evidence_url: "https://example.com/result" },
  { block_id: "release", revision: 3, holder_session: "session-release" },
  {
    block_id: "cancel",
    revision: 2,
    state: "dropped",
    reason: "Replaced by the release task.",
    decided_by: { person: "ada@example.com", link: "dispatch://PLAN-1/comment/decided" },
  },
];
const AT = "2026-01-01T00:00:00Z";
const ACTOR = { kind: "session" as const, id: "session-check-in" };
const OWNER = {
  item_id: "item-0",
  issue: ISSUE,
  block_id: "review",
  title: "Review the draft",
  state: "open" as const,
  revision: 1,
  updated_at: AT,
  updated_by: ACTOR,
};
const DONE = {
  ...OWNER,
  state: "done" as const,
  revision: 2,
  evidence_url: "https://example.com/result",
};
const RELEASE = { ...OWNER, item_id: "item-1", block_id: "release", title: "Release", revision: 3 };
const HELD = { ...RELEASE, revision: 4, holder_session: "session-release" };
const CANCEL = { ...OWNER, item_id: "item-2", block_id: "cancel", title: "Cancel", revision: 2 };
const DROPPED = {
  ...CANCEL,
  revision: 3,
  state: "dropped" as const,
  reason: "Replaced by the release task.",
  decided_by: {
    person: "ada@example.com",
    link: "dispatch://PLAN-1/comment/decided",
    confirmed: false,
  },
};
const EVENT = {
  id: 10,
  seq: 8,
  type: "plan.updated",
  actor: ACTOR,
  created_at: AT,
  notify: false,
  payload: {
    note: NOTE,
    changes: [
      { item_id: "item-0", revision: 2, from: OWNER, to: DONE },
      { item_id: "item-1", revision: 4, from: RELEASE, to: HELD },
      { item_id: "item-2", revision: 3, from: CANCEL, to: DROPPED },
    ],
  },
};
const ITEMS = {
  goal: {
    goal_id: "goal-1",
    holder: { kind: "session", session_id: "session-check-in" },
    objective: { title: "x".repeat(30_000) },
  },
  items: [
    { ...DONE, kind: "owner" },
    { ...HELD, kind: "owner" },
    { ...DROPPED, kind: "owner" },
    {
      item_id: "legion/1/default",
      issue: ISSUE,
      block_id: "",
      kind: "legion",
      title: "Default task",
      task_state: "held",
      steps: [],
    },
  ],
  closed: { done: 1, dropped: 1 },
  legion_managed: true,
  latest_check_in: { seq: 8, at: AT, actor: ACTOR, ...EVENT.payload },
};
const HISTORY = {
  items: [ITEMS.latest_check_in],
  next_before: null,
  total: 1,
  limit: 3,
  offset: 0,
};

interface RequestRead {
  method: string;
  path: string;
  key: string | null;
  body: unknown;
}

const requests: RequestRead[] = [];
const makeDirectory = temporaryDirectories("dispatch-plan-update");
let stateDir: string;
let refused = false;
let server: Bun.Server<undefined>;
const answer = keyedLayer(
  (request: Request) => {
    const path = new URL(request.url).pathname;
    if (request.method === "GET" && path === `${ROOT}/items`) return Response.json(ITEMS);
    if (request.method === "GET" && path === `${ROOT}/plan-updates`) return Response.json(HISTORY);
    if (request.method === "POST" && path === `${ROOT}/plan-updates`) {
      if (refused) {
        return Response.json(
          { code: "PLAN_ITEM_REVISION", error: "Read the item before changing its revision." },
          { status: 409 }
        );
      }
      const replayed = requests.filter(({ key }) => key === KEY).length > 1;
      return Response.json(
        { event: EVENT },
        { headers: replayed ? { [IDEMPOTENCY_REPLAYED_HEADER]: "?1" } : {} }
      );
    }
    return Response.json({ error: `Unexpected ${request.method} ${path}` }, { status: 400 });
  },
  { judged: (response) => response.status !== 400 }
);

beforeAll(() => {
  server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
      const text = await request.text();
      requests.push({
        method: request.method,
        path: url.pathname + url.search,
        key,
        body: text === "" ? undefined : JSON.parse(text),
      });
      return answer(request);
    },
  });
});
afterAll(() => server?.stop(true));
beforeEach(() => {
  requests.length = 0;
  refused = false;
  stateDir = makeDirectory();
});

async function run(
  argv: readonly string[],
  options: { file?: string; host?: "omp" | "claude" } = {}
) {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: options.host ?? "omp",
      DISPATCH_SESSION_ID: "session-check-in",
      CLAUDE_CODE_SESSION_ID: "session-check-in",
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => {
        if (path !== "changes.json" || options.file === undefined) {
          throw new Error(`Unexpected read ${path}`);
        }
        return options.file;
      },
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

test("plan-update sends the same batch and key for every input form and prints the complete replay", async () => {
  const help = await run(["plan-update", "--help"]);
  expect(help.code, help.stderr).toBe(0);
  const describedFlags = new Map(
    [...help.stdout.matchAll(/^ {2}(--[a-z-]+)(?: [^\n]*)?\n((?: {6}[^\n]*\n)*)/gm)].map(
      ([, flag, description]) => [flag, description]
    )
  );
  for (const flag of ["--change", "--changes-json", "--changes-json-file"]) {
    expect(describedFlags.get(flag)).toBeDefined();
    expect(describedFlags.get(flag)).not.toMatch(/\bRequired\./);
  }

  for (const flags of [
    ["--changes-json", JSON.stringify(CHANGES)],
    ["--changes-json-file", "changes.json"],
    CHANGES.flatMap((change) => ["--change", JSON.stringify(change)]),
  ]) {
    const { code, stdout, stderr } = await run([...UPDATE, ...flags, "--idempotency-key", KEY], {
      file: JSON.stringify(CHANGES),
    });
    expect(code, stdout + stderr).toBe(0);
    expect(stderr).toBe("");
    expect(JSON.parse(stdout)).toEqual({ event: EVENT });
  }
  expect(requests).toEqual(
    Array.from({ length: 3 }, () => ({
      method: "POST",
      path: `${ROOT}/plan-updates`,
      key: KEY,
      body: { note: NOTE, changes: CHANGES },
    }))
  );
});

test("ordinary plan-updates mint different request keys", async () => {
  const args = [...UPDATE, "--changes-json", JSON.stringify(CHANGES)];
  expect((await run(args)).code).toBe(0);
  expect((await run(args)).code).toBe(0);
  expect(requests.map(({ key }) => key)).toEqual([expect.any(String), expect.any(String)]);
  expect(new Set(requests.map(({ key }) => key)).size).toBe(2);
});

test.each([
  ["malformed JSON", ["--change", "{"]],
  ["nested array", ["--change", JSON.stringify(CHANGES)]],
  [
    "mixed flags",
    ["--change", JSON.stringify(CHANGES[0]), "--changes-json", JSON.stringify(CHANGES)],
  ],
  ["both selectors", ["--change", '{"item_id":"item-0","block_id":"review","revision":1}']],
  [
    "sent confirmation",
    [
      "--change",
      '{"item_id":"item-0","revision":1,"decided_by":{"person":"ada@example.com","link":"https://example.com/decision","confirmed":true}}',
    ],
  ],
  ["invalid key", ["--change", JSON.stringify(CHANGES[0]), "--idempotency-key", "bad key"]],
])("plan-update refuses %s before making a request", async (_name, flags) => {
  const result = await run([...UPDATE, ...flags]);
  expect(result.code, result.stdout + result.stderr).toBe(2);
  expect(requests).toEqual([]);
});

test("plan-update reports a server refusal without printing a success event", async () => {
  refused = true;
  const { code, stdout, stderr } = await run([
    ...UPDATE,
    "--changes-json",
    JSON.stringify(CHANGES),
  ]);
  expect(code, stdout + stderr).toBe(1);
  expect(stdout).toContain("PLAN_ITEM_REVISION");
  expect(stdout).not.toContain('"event":');
  expect(requests).toHaveLength(1);
});

test("items returns the full read, including later goal and Legion task data", async () => {
  const { code, stdout, stderr } = await run(["items", "--issue", ISSUE], { host: "claude" });
  expect(code, stdout + stderr).toBe(0);
  expect(JSON.parse(stdout)).toEqual(ITEMS);
  expect(requests).toEqual([{ method: "GET", path: `${ROOT}/items`, key: null, body: undefined }]);
});

test("listPlanUpdates uses the unkeyed history route with the requested page", async () => {
  const client = new DispatchClient(server.url.origin, bearerCredential(TOKEN));
  expect(await client.listPlanUpdates(ISSUE, { before: 12, limit: 3 })).toEqual(HISTORY);
  expect(requests).toEqual([
    { method: "GET", path: `${ROOT}/plan-updates?before=12&limit=3`, key: null, body: undefined },
  ]);
});
