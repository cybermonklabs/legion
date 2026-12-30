import { afterAll, beforeAll, expect, test } from "bun:test";
import { join } from "node:path";
import { settled } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";

import { pullRequestIdOf } from "./fake-github-ids";
import { withoutHarnessPort } from "./harness-ports";

interface ListedPull {
  readonly base?: { readonly repo?: { readonly id?: number } };
  readonly id?: number;
}

interface PullRead extends ListedPull {
  readonly html_url?: string;
  readonly number?: number;
}

interface Answer extends PullRead {
  readonly check_runs?: readonly { readonly pull_requests?: readonly ListedPull[] }[];
  readonly check_suites?: readonly { readonly pull_requests?: readonly ListedPull[] }[];
  readonly error?: string;
}

let fake: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let baseURL = "";

async function listeningPort(child: Subprocess<"ignore", "pipe", "inherit">): Promise<string> {
  const decoder = new TextDecoder();
  let printed = "";
  for await (const chunk of child.stdout) {
    printed += decoder.decode(chunk, { stream: true });
    const port = printed.match(/^fake github listener on 127\.0\.0\.1:(\d+)$/m)?.[1];
    if (port !== undefined && printed.includes(`:${port}\n`)) return port;
  }
  throw new Error(`the fake GitHub exited before it listened: ${printed}`);
}

beforeAll(async () => {
  fake = Bun.spawn([process.execPath, "--no-env-file", join(import.meta.dir, "fake-github.ts")], {
    env: withoutHarnessPort("fakeGithub"),
    stderr: "inherit",
    stdin: "ignore",
    stdout: "pipe",
  });
  const port = await settled("the fake GitHub prints the port it listens on", listeningPort(fake));
  baseURL = `http://127.0.0.1:${port}`;
});

afterAll(async () => {
  fake?.kill();
  await fake?.exited;
});

async function call<T = Answer>(method: string, path: string, body?: unknown) {
  const response = await fetch(`${baseURL}${path}`, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: { "content-type": "application/json" },
    method,
  });
  return { body: (await response.json()) as T, status: response.status };
}

const sha = (character: string) => character.repeat(40);
const pull = (fields: Record<string, unknown> = {}) => ({
  head_sha: sha("a"),
  state: "open",
  title: "a pull",
  ...fields,
});
const run = (fields: Record<string, unknown>) => ({
  check_suite_id: 1,
  conclusion: null,
  id: 1,
  name: "a check",
  status: "queued",
  ...fields,
});
const suite = (fields: Record<string, unknown>) => ({
  conclusion: null,
  id: 1,
  status: "queued",
  ...fields,
});

async function listedPull(repository: string, commit: string): Promise<ListedPull | undefined> {
  const { body } = await call("GET", `/repos/${repository}/commits/${commit}/check-suites`);
  return body.check_suites?.[0]?.pull_requests?.[0];
}

async function runListedPull(repository: string, commit: string): Promise<ListedPull | undefined> {
  const { body } = await call("GET", `/repos/${repository}/commits/${commit}/check-runs`);
  return body.check_runs?.[0]?.pull_requests?.[0];
}

const forkAndBase = (fork: Record<string, unknown>) => ({
  "acme/widgets": {
    ...fork,
    database_id: 300_001,
    pulls: { "96": pull({ base_repo: "upstream/widgets" }), "97": pull() },
  },
  "upstream/widgets": { database_id: 300_002, pulls: { "4": pull() } },
});

const checksOf = (check: (fields: Record<string, unknown>) => object) => ({
  [sha("c")]: [check({ pull_requests: [96] })],
  [sha("d")]: [check({ pull_requests: [96], pull_requests_base: "upstream/widgets" })],
});

test("a pull read answers the id the drivers derive from the repository id and the number", async () => {
  const seed = await call("PUT", "/__fixture/repos", {
    "acme/widgets": { database_id: 256_001, pulls: { "5": pull() } },
  });
  expect(seed.status).toBe(200);
  const read = await call("GET", "/repos/acme/widgets/pulls/5");
  expect(read.body.id).toBe(pullRequestIdOf(256_001, 5));
  expect(read.body.base?.repo?.id).toBe(256_001);
});

test("a fork pull's read answers both ids from the base it names", async () => {
  expect((await call("PUT", "/__fixture/repos", forkAndBase({}))).status).toBe(200);
  const read = await call("GET", "/repos/acme/widgets/pulls/96");
  expect(read.body.base?.repo?.id).toBe(300_002);
  expect(read.body.id).toBe(pullRequestIdOf(300_002, 96));
});

test.each([
  ["check suite", { check_suites: checksOf(suite) }, listedPull],
  ["check run", { check_runs: checksOf(run) }, runListedPull],
])("a %s's pull list takes both ids from the base the check names", async (_, checks, listed) => {
  expect((await call("PUT", "/__fixture/repos", forkAndBase(checks))).status).toBe(200);
  const unnamed = await listed("acme/widgets", sha("c"));
  expect(unnamed?.base?.repo?.id).toBe(300_001);
  expect(unnamed?.id).toBe(pullRequestIdOf(300_001, 96));
  const named = await listed("acme/widgets", sha("d"));
  const direct = await call("GET", "/repos/acme/widgets/pulls/96");
  expect(named?.base?.repo?.id).toBe(300_002);
  expect(named?.id).toBe(pullRequestIdOf(300_002, 96));
  expect(direct.body.id).toBe(named?.id);
});

test("a commit's pull list answers each pull with the ids of its own base", async () => {
  const seed = forkAndBase({ commit_pulls: { [sha("f")]: [96, "upstream/widgets#4", 97] } });
  expect((await call("PUT", "/__fixture/repos", seed)).status).toBe(200);
  const read = await call<PullRead[]>("GET", `/repos/acme/widgets/commits/${sha("f")}/pulls`);
  expect(read.status).toBe(200);
  expect(read.body.map(({ base, html_url, id }) => [html_url, base?.repo?.id, id])).toEqual([
    ["https://github.com/acme/widgets/pull/96", 300_002, pullRequestIdOf(300_002, 96)],
    ["https://github.com/upstream/widgets/pull/4", 300_002, pullRequestIdOf(300_002, 4)],
    ["https://github.com/acme/widgets/pull/97", 300_001, pullRequestIdOf(300_001, 97)],
  ]);
});

test.each([
  ["check run", { check_runs: { [sha("e")]: [run({ pull_requests: [7] })] } }],
  ["check suite", { check_suites: { [sha("e")]: [suite({ pull_requests: [7] })] } }],
])("a seed is refused when a pull only a %s lists shares a stored pull's id", async (_, checks) => {
  const seed = await call("PUT", "/__fixture/repos", {
    "acme/one": { database_id: 400_001, pulls: { "7": pull() } },
    "acme/two": { ...checks, database_id: 400_001 },
  });
  expect(seed.status).toBe(409);
  expect(seed.body.error).toContain("acme/one#7 and acme/two#7");
});

test("a seed is accepted when a check lists the stored pull itself", async () => {
  const seed = await call("PUT", "/__fixture/repos", {
    "acme/one": {
      check_suites: { [sha("e")]: [suite({ pull_requests: [7] })] },
      database_id: 400_001,
      pulls: { "7": pull() },
    },
  });
  expect(seed.status).toBe(200);
});

test("a rename keeps the pull id for the renamed repository and for a fork that names the old base", async () => {
  const seed = await call("PUT", "/__fixture/repos", {
    "acme/fork": { database_id: 500_002, pulls: { "3": pull({ base_repo: "upstream/widgets" }) } },
    "upstream/widgets": { database_id: 500_001, pulls: { "3": pull() } },
  });
  expect(seed.status).toBe(200);
  const renamed = await call("POST", "/__fixture/repos/rename", {
    from: "upstream/widgets",
    to: "upstream/gadgets",
  });
  expect(renamed.status).toBe(200);
  const want = pullRequestIdOf(500_001, 3);
  expect((await call("GET", "/repos/upstream/gadgets/pulls/3")).body.id).toBe(want);
  expect((await call("GET", "/repos/acme/fork/pulls/3")).body.id).toBe(want);
});

test("a rename keeps the pull id of a repository seeded with no database id", async () => {
  const seed = await call("PUT", "/__fixture/repos", {
    "acme/fork": { pulls: { "3": pull({ base_repo: "upstream/widgets" }) } },
    "upstream/widgets": { pulls: { "3": pull() } },
  });
  expect(seed.status).toBe(200);
  const ids = (upstream: string) =>
    Promise.all(
      [`/repos/${upstream}/pulls/3`, "/repos/acme/fork/pulls/3"].map(
        async (path) => (await call("GET", path)).body.id
      )
    );
  const before = await ids("upstream/widgets");
  expect(before[0]).toBeNumber();
  expect(before[1]).toBe(before[0]);
  const renamed = await call("POST", "/__fixture/repos/rename", {
    from: "upstream/widgets",
    to: "upstream/gadgets",
  });
  expect(renamed.status).toBe(200);
  expect(await ids("upstream/gadgets")).toEqual(before);
});
