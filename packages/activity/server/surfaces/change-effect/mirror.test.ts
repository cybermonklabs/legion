import { afterEach, expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { effectResponseSchema } from "./contract";
import { type Git, type MirrorSnapshot, mirrorPath, refreshMirror, systemGit } from "./mirror";
import { changeEffectRoutes } from "./route";
import { readEvidence } from "./source";
import { migrations, mirrorReader, mirrorStep, writeMirror } from "./storage";
import { origin as makeOrigin } from "./test-origin";

// Each row clones and fetches a small repository and publishes a SQLite file.
const temp = temporaryDirectories("activity-change-effect-mirror", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
// A row that builds a repository and refreshes its mirror starts dozens of Git processes; on a
// loaded machine that took several times the command's 5 s guard, so the guard is twice the
// slowest time seen.
const gitRowGuardMs = 40_000;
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

const origin = async () => makeOrigin(await temp());

test(
  "a treeless mirror counts how much of the default branch's first-parent history each head holds",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin();
    const mirrors = join(repo.root, "data", "change-effect-mirrors");
    const heads = [
      repo.second,
      repo.feature,
      repo.pull,
      repo.merged,
      repo.lost,
      repo.synced,
      "not-a-revision",
    ];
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
      [repo.synced]: 3,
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
        { head: repo.pull, contained: 2, checked: 4, tip: third, targets: [] },
        { head: third, contained: 4, checked: 4, tip: third, targets: [] },
      ].toSorted((a, b) => a.head.localeCompare(b.head))
    );
  },
  gitRowGuardMs
);

test(
  "the branch tips are stamped when the fetch begins, and the mirror when it ends",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin();
    const calls: { args: readonly string[]; started: number; ended: number }[] = [];
    const git: Git = async (args, querySignal, input) => {
      const started = Date.now();
      const result = await repo.git(args, querySignal, input);
      // Each call ends at least a millisecond after it starts, so the two stamps are told apart.
      while (Date.now() <= started) await Promise.resolve();
      calls.push({ args, started, ended: Date.now() });
      return result;
    };
    const snapshot = await refreshMirror(
      git,
      {
        root: join(repo.root, "data", "change-effect-mirrors"),
        repository: "example/project",
        remote: repo.remote,
        heads: [repo.merged],
      },
      signal
    );
    const fetch = calls.find(({ args }) => args.includes("fetch"));
    const graph = calls.find(({ args }) => args.includes("commit-graph"));
    expect(fetch && graph).toBeTruthy();
    expect(snapshot.tipsAt).toBeLessThanOrEqual(fetch?.started ?? 0);
    expect(snapshot.fetchedAt).toBeGreaterThanOrEqual(graph?.ended ?? Number.POSITIVE_INFINITY);
    expect(snapshot.tips).toContainEqual({ branch: "main", tip: repo.merged });
  },
  gitRowGuardMs
);

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
});

test(
  "a full replay reads ancestry from the refreshed mirror and calls no GitHub API",
  async () => {
    useRowGuard(gitRowGuardMs);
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
    const git: Git = (args, querySignal, input) => {
      gitCalls.push([...args]);
      return repo.git(args, querySignal, input);
    };
    const changeMs = Date.parse("2026-01-02T00:00:00Z");
    const hour = 3_600_000;
    const at = (offset: number) => String(changeMs + offset);
    const comparisonRuns = [
      [repo.merged, "600000", 0, at(hour), []],
      [repo.pull, "400000", 0, at(hour), ["7"]],
      [repo.feature, "300000", 0, at(-hour), []],
      [repo.lost, "200000", 0, at(hour), []],
    ];
    const rows: Record<string, unknown[]> = {
      heads: [
        {
          repository: "example/project",
          heads: comparisonRuns.map(([head]) => head),
        },
      ],
      targets: [{ repository: "example/project", revisions: [] }],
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
      "pull-bases": [{ number: "7", bases: ["main"] }],
      // No merge record dates main, so the push of the change revision to main does; the next
      // push, which moves main on from it, closes that state.
      "branch-pushes": [
        { branch: "main", before: repo.second, after: repo.merged, at_ms: at(5_000) },
        { branch: "main", before: repo.merged, after: repo.second, at_ms: at(2 * hour) },
      ],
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
    const gitCallsAtPublish = gitCalls.length;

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
    expect(gitCalls.length).toBe(gitCallsAtPublish);
    expect(githubCalls).toEqual([]);
  },
  gitRowGuardMs
);

function headsStore(
  heads: () => string[],
  seen: Record<string, unknown>[] = [],
  targets: () => string[] = () => []
): StoreReader {
  return async function* (sql, params, decode) {
    if (sql.includes("change-effect: targets")) {
      yield decode({ repository: "example/project", revisions: targets() });
      return;
    }
    if (!sql.includes("change-effect: heads")) throw new Error(`Unexpected store query: ${sql}`);
    seen.push({ ...params });
    yield decode({ repository: "example/project", heads: heads() });
  };
}

test(
  "a head placed once keeps its place after its branch is deleted",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin();
    await repo.run("switch", "-q", "-c", "topic");
    const topic = await repo.commit("topic work");
    await repo.run("switch", "-q", "main");
    const data = await temp();
    const model = openModel(join(data, "activity.sqlite"), migrations);
    const step = mirrorStep({
      store: headsStore(() => [topic]),
      git: repo.git,
      root: join(data, "change-effect-mirrors"),
      repositories: ["example/project"],
      windows: [],
      remote: () => repo.remote,
    });
    const read = () =>
      mirrorReader(model.db)("example/project", repo.merged, [topic])?.heads.get(topic);
    await model.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal, [step]);
    expect(read()).toMatchObject({ contained: 3, checked: 3, current: true, present: true });

    await repo.run("branch", "-q", "-D", "topic");
    await repo.commit("fourth");
    await model.refresh(empty, { from: 1, to: 2, observedAt: 4 }, signal, [step]);
    const refs = await repo.git(
      ["-C", mirrorPath(join(data, "change-effect-mirrors"), "example/project"), "for-each-ref"],
      signal
    );
    expect(refs.stdout).not.toContain("refs/heads/topic");
    expect(read()).toMatchObject({ contained: 3, checked: 4, current: true, present: true });
    model.close();
  },
  gitRowGuardMs
);

test("a stored answer is never overwritten by unknown", () => {
  const model = openModel(":memory:", migrations);
  const head = "a".repeat(40);
  const snapshot = (
    contained: number | null,
    checked: number,
    fetchedAt: number
  ): MirrorSnapshot => {
    const chain = Array.from({ length: checked }, (_, index) =>
      index.toString(16).padStart(40, "0")
    );
    return {
      repository: "example/project",
      branch: "main",
      chain,
      bytes: 1,
      fetchedAt,
      heads: [{ head, contained, checked, tip: chain.at(-1) ?? null, targets: [] }],
      targets: [],
    };
  };
  model.db.transaction(() =>
    writeMirror(model.db, { repository: "example/project", snapshot: snapshot(3, 3, 1) })
  )();
  model.db.transaction(() =>
    writeMirror(model.db, { repository: "example/project", snapshot: snapshot(null, 5, 2) })
  )();
  expect(
    mirrorReader(model.db)("example/project", "0".repeat(40), [head])?.heads.get(head)
  ).toEqual({
    contained: 3,
    checked: 3,
    current: true,
    present: false,
    holdsChange: false,
  });
  model.close();
});

// settled() fails the row at its deadline, so a regression fails here instead of hanging.
test("a git call that never returns cannot hold the refresh", async () => {
  const stalled: Git = () => new Promise(() => undefined);
  const data = await temp();
  await expect(
    settled(
      "a mirror refresh whose git never returns",
      refreshMirror(
        stalled,
        {
          root: data,
          repository: "example/project",
          remote: "file:///nowhere",
          heads: [],
          deadlineMs: 50,
        },
        signal
      )
    )
  ).rejects.toThrow("did not finish within");
  const model = openModel(join(data, "activity.sqlite"), migrations);
  const step = mirrorStep({
    store: headsStore(() => []),
    git: stalled,
    root: join(data, "change-effect-mirrors"),
    repositories: ["example/project"],
    windows: [],
    deadlineMs: 50,
  });
  const generation = await settled(
    "a refresh whose mirror git never returns",
    model.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal, [step])
  );
  expect(generation.refreshError).toBeNull();
  expect(mirrorReader(model.db)("example/project", "0".repeat(40), [])?.error).toContain(
    "did not finish within"
  );
  model.close();
});

test("a failed run heads query is recorded on each mirror and the generation still publishes", async () => {
  const failing: StoreReader = (_sql, _params, _decode, _signal) => {
    throw new Error("the store refused the read");
  };
  const model = openModel(":memory:", migrations);
  const step = mirrorStep({
    store: failing,
    git: () => Promise.reject(new Error("git must not run without heads")),
    root: "/nonexistent",
    repositories: ["example/project", "example/other"],
    windows: [],
  });
  const generation = await model.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal, [step]);
  expect(generation.refreshError).toBeNull();
  for (const repository of ["example/project", "example/other"]) {
    expect(mirrorReader(model.db)(repository, "0".repeat(40), [])?.error).toBe(
      "The store did not return the run heads: the store refused the read"
    );
  }
  model.close();
});

test("a mirror step that fails as a whole keeps its rows, and the mirror line says why", async () => {
  const model = openModel(":memory:", migrations);
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    model.db.run(
      "INSERT INTO change_effect_mirrors (repository, branch, length, bytes, fetched_at) VALUES ('example/project', 'main', 1, 1, 2)"
    );
    const stalled = mirrorStep({
      store: headsStore(() => []),
      git: () => new Promise(() => undefined),
      root: await temp(),
      repositories: ["example/project"],
      windows: [],
    });
    const read = () => mirrorReader(model.db)("example/project", "0".repeat(40), []);
    expect(read()?.error).toBeNull();
    const generation = await settled(
      "a refresh whose mirror step passes its budget",
      model.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal, [stalled], {
        surfaceBudgetMs: 100,
      })
    );
    expect(generation.refreshError).toBeNull();
    expect(read()).toMatchObject({ fetchedAt: 2, error: "its refresh took longer than 100 ms" });
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("the refresh asks for the heads of the last sixteen days and of each configured window", async () => {
  const seen: Record<string, unknown>[] = [];
  const now = Date.parse("2026-01-10T00:00:00Z");
  const window = {
    from: Date.parse("2025-12-01T00:00:00Z"),
    to: Date.parse("2025-12-08T00:00:00Z"),
  };
  const model = openModel(":memory:", migrations);
  const step = mirrorStep({
    store: headsStore(() => [], seen),
    git: () => Promise.reject(new Error("offline")),
    root: "/nonexistent",
    repositories: ["example/project"],
    windows: [window],
    now: () => now,
  });
  await model.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal, [step]);
  model.close();
  expect(seen).toHaveLength(1);
  expect(seen[0]).toMatchObject({
    repositories: ["example/project"],
    starts: [now - 16 * 24 * 3_600_000, window.from],
    ends: [now, window.to],
  });
});

test("git runs with no lazy fetch, no prompt and a low-speed limit", async () => {
  const result = await systemGit({ ...process.env, GIT_CONFIG_GLOBAL: "/dev/null" })(
    [
      "-c",
      "alias.show-env=!printenv GIT_NO_LAZY_FETCH GIT_TERMINAL_PROMPT GIT_HTTP_LOW_SPEED_LIMIT GIT_HTTP_LOW_SPEED_TIME",
      "show-env",
    ],
    signal
  );
  expect(result.stdout.trim().split("\n")).toEqual(["1", "0", "1000", "60"]);
});
