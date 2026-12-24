import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { effectResponseSchema } from "./contract";
import { type Git, mirrorPath, refreshMirror, systemGit } from "./mirror";
import { changeEffectRoutes } from "./route";
import { readEvidence } from "./source";
import { migrations, mirrorReader, mirrorStep } from "./storage";

// Each row clones and fetches a small repository and publishes a SQLite file.
const temp = temporaryDirectories("activity-change-effect-mirror", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
const signal = new AbortController().signal;
const empty: Sources = {
  async *issues() {},
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

async function origin() {
  const root = await temp();
  const env = { ...process.env, ...versionControlEnvironment(join(root, "home")) };
  const work = join(root, "origin");
  const git = systemGit(env);
  const run = async (...args: string[]) => {
    const result = await git(["-C", work, ...args], signal);
    if (result.code !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const commit = async (message: string) => {
    await run("commit", "--allow-empty", "-q", "-m", message);
    return run("rev-parse", "HEAD");
  };
  const init = await git(["init", "-q", "-b", "main", work], signal);
  if (init.code !== 0) throw new Error(init.stderr);
  await run("config", "user.name", "Legion Test");
  await run("config", "user.email", "legion-test@example.invalid");
  // A file:// remote goes through upload-pack, which serves the treeless filter only when allowed.
  await run("config", "uploadpack.allowFilter", "true");
  const first = await commit("first");
  await run("switch", "-q", "-c", "feature");
  const feature = await commit("feature");
  await run("switch", "-q", "main");
  const second = await commit("second");
  await run("merge", "-q", "--no-ff", "-m", "merge feature", "feature");
  const merged = await run("rev-parse", "HEAD");
  await run("switch", "-q", "-c", "pull", second);
  const pull = await commit("pull request head");
  await run("update-ref", "refs/pull/7/head", pull);
  await run("switch", "-q", "-c", "lost", first);
  const lost = await commit("never pushed anywhere the mirror reads");
  await run("switch", "-q", "main");
  await run("branch", "-q", "-D", "pull", "lost", "feature");
  const remote = `file://${work}`;
  return { root, env, work, remote, git, run, commit, first, second, feature, merged, pull, lost };
}

test("a treeless mirror counts how much of the default branch's first-parent history each head holds", async () => {
  const repo = await origin();
  const mirrors = join(repo.root, "data", "change-effect-mirrors");
  const heads = [repo.second, repo.feature, repo.pull, repo.merged, repo.lost, "not-a-revision"];
  const snapshot = await refreshMirror(
    repo.git,
    { root: mirrors, repository: "example/project", remote: repo.remote, heads },
    signal
  );
  expect(snapshot.branch).toBe("main");
  expect(snapshot.chain).toEqual([repo.first, repo.second, repo.merged]);
  expect(snapshot.bytes).toBeGreaterThan(0);
  expect(
    Object.fromEntries(snapshot.heads.map(({ head, contained }) => [head, contained]))
  ).toEqual({
    [repo.second]: 2,
    [repo.feature]: 1,
    [repo.pull]: 2,
    [repo.merged]: 3,
    [repo.lost]: null,
  });
  const filter = await repo.git(
    ["-C", mirrorPath(mirrors, "example/project"), "config", "remote.origin.partialclonefilter"],
    signal
  );
  expect(filter.stdout.trim()).toBe("tree:0");

  const third = await repo.commit("third");
  const again = await refreshMirror(
    repo.git,
    {
      root: mirrors,
      repository: "example/project",
      remote: repo.remote,
      heads: [repo.pull, third],
    },
    signal
  );
  expect(again.chain.at(-1)).toBe(third);
  expect(again.heads.toSorted((a, b) => a.head.localeCompare(b.head))).toEqual(
    [
      { head: repo.pull, contained: 2, checked: 4 },
      { head: third, contained: 4, checked: 4 },
    ].toSorted((a, b) => a.head.localeCompare(b.head))
  );
});

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
});

test("a full replay reads ancestry from the refreshed mirror and calls no GitHub API", async () => {
  const repo = await origin();
  const githubCalls: string[] = [];
  globalThis.fetch = Object.assign(
    async (request: RequestInfo | URL) => {
      const url = new URL(request instanceof Request ? request.url : request);
      if (url.hostname === "github.com" || url.hostname.endsWith(".github.com")) {
        githubCalls.push(url.href);
      }
      return new Response("{}", { status: 599 });
    },
    { preconnect: realFetch.preconnect }
  ) as typeof fetch;
  // Control: the counter sees a GitHub API call when one is made.
  await fetch("https://api.github.com/repos/example/project/compare/a...b");
  expect(githubCalls).toHaveLength(1);
  githubCalls.length = 0;

  const gitCalls: string[][] = [];
  const git: Git = (args, querySignal) => {
    gitCalls.push([...args]);
    return repo.git(args, querySignal);
  };
  const changeMs = Date.parse("2026-01-02T00:00:00Z");
  const hour = 3_600_000;
  const at = (offset: number) => String(changeMs + offset);
  const comparisonRuns = [
    [repo.merged, "600000", 0, at(hour), []],
    [repo.pull, "400000", 0, at(hour), ["7"]],
    [repo.feature, "300000", 0, at(hour), []],
    [repo.lost, "200000", 0, at(hour), []],
  ];
  const rows: Record<string, unknown[]> = {
    heads: [
      {
        repository: "example/project",
        heads: comparisonRuns.map(([head]) => head),
      },
    ],
    changes: [],
    "push-destination": [
      { id: "42", revision: repo.merged, at_ms: at(5_000), through_ms: at(6_000) },
    ],
    "workflow-duration": [
      {
        cohort: "baseline",
        total: "1",
        attempts: [[repo.second, "800000", 0, at(-hour), []]],
        workflow_ids: ["9"],
        first_ms: at(-hour),
        last_ms: at(-hour),
        through_ms: at(6_000),
        unplaced: "0",
      },
      {
        cohort: "comparison",
        total: "4",
        attempts: comparisonRuns,
        workflow_ids: ["9"],
        first_ms: at(hour),
        last_ms: at(hour),
        through_ms: at(2 * hour),
        unplaced: "0",
      },
    ],
    capture: [
      {
        baseline_before: at(-25 * hour),
        baseline_first: at(-23 * hour),
        baseline_last: at(-hour),
        baseline_gap: String(2 * hour),
        baseline_after: at(1_000),
        comparison_before: at(30_000),
        comparison_first: at(hour),
        comparison_last: at(23 * hour),
        comparison_gap: String(2 * hour),
        comparison_after: at(24 * hour + 60_000),
      },
    ],
    "pull-bases": [{ number: "7", base: "main" }],
  };
  const queries: string[] = [];
  const store: StoreReader = async function* (sql, _params, decode) {
    const name = sql.match(/^\/\* change-effect: ([\w-]+) \*\//)?.[1] ?? "";
    queries.push(name);
    const answer = rows[name];
    if (answer === undefined) throw new Error(`Unexpected store query: ${name}`);
    for (const row of answer) yield decode(row);
  };

  const data = await temp();
  const model = openModel(join(data, "activity.sqlite"), migrations);
  const step = mirrorStep({
    store,
    git,
    root: join(data, "change-effect-mirrors"),
    repositories: ["example/project"],
    windows: [],
    remote: () => repo.remote,
  });
  await model.refresh(
    empty,
    { from: changeMs, to: changeMs + 25 * hour, observedAt: changeMs + 26 * hour },
    signal,
    [step]
  );

  const handler = createHandler(
    changeEffectRoutes([], {
      evidence: (input, querySignal, changeNumbers) =>
        readEvidence(store, input, querySignal, {
          mirror: mirrorReader(model.db),
          dispatchOrigin: null,
          changeNumbers,
        }),
      merge: async () => null,
    })
  );
  const response = await handler(
    new Request("http://localhost/api/change-effect", {
      method: "POST",
      headers: { "Content-Type": "application/json", "Tailscale-User-Login": "tester" },
      body: JSON.stringify({
        repository: "example/project",
        changeKind: "merge",
        changeAt: "2026-01-02T00:00:00Z",
        revision: repo.merged,
        destination: "refs/heads/main",
        metric: "workflow-duration",
        workflow: ".github/workflows/check.yaml",
        workflowEvent: "pull_request",
        baseline: { from: "2026-01-01T00:00:00Z", to: "2026-01-02T00:00:00Z" },
        comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-03T00:00:00Z" },
        cutoff: "2026-01-03T00:10:00Z",
        criteria: {
          medianPercent: 75,
          medianMinutes: null,
          p90Percent: 100,
          minSamples: 20,
          maxMissingPercent: 10,
          sourceKind: "reader",
          source: null,
        },
      }),
    })
  );
  expect(response.status).toBe(200);
  const result = effectResponseSchema.parse(await response.json());
  model.close();

  expect(result.containment).toEqual({ contains: 2, lacks: 1, unknown: 1 });
  expect(result.comparison).toMatchObject({ total: 2, measured: 2, median: 400_000 });
  expect(result.coverage[0]).toMatchObject({ source: "Git mirror", state: "observed" });
  expect(queries).toContain("heads");
  expect(gitCalls.some((args) => args.includes("fetch"))).toBe(true);
  expect(gitCalls.flat().filter((arg) => arg.includes("github.com"))).toEqual([]);
  expect(githubCalls).toEqual([]);
});
