import { afterEach, expect, spyOn, test } from "bun:test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { visibleRepositoriesSql } from "../../sources/visibility";
import { effectResponseSchema } from "./contract";
import { type Git, type MirrorSnapshot, mirrorPath, refreshMirror, systemGit } from "./mirror";
import { changeEffectRoutes } from "./route";
import { readEvidence } from "./source";
import { migrations, mirrorReader, mirrorStep, type Window, writeMirror } from "./storage";
import { origin as makeOrigin } from "./test-origin";

// Each row clones and fetches a small repository and publishes a SQLite file.
const temp = temporaryDirectories("activity-change-effect-mirror", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
// A row that builds a repository and refreshes its mirror spawns some 40 git processes; on a
// loaded box it took up to 18 s, past the command's 5 s guard, so it takes twice that.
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
      // Each head was received just now, so it is in the slice that the refresh reads.
      heads: comparisonRuns.map(([head]) => ({
        repository: "example/project",
        fact: `push-${head}`,
        revision: head,
        received_ms: String(Date.now()),
        windowed: 0,
      })),
      "run-heads": [],
      targets: [],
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
    const store: StoreReader = async function* (sql, params, decode) {
      if (sql === visibleRepositoriesSql) {
        for (const repository of params.repositories as string[]) yield decode({ repository });
        return;
      }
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

// A store that shows example/project and received each of these heads just now.
function headsStore(heads: () => string[]): StoreReader {
  return async function* (sql, params, decode) {
    if (sql === visibleRepositoriesSql) {
      for (const repository of params.repositories as string[]) yield decode({ repository });
      return;
    }
    const kind = sql.match(/^\/\* change-effect: (heads|run-heads|targets) \*\//)?.[1];
    if (kind === undefined) throw new Error(`Unexpected store query: ${sql}`);
    if (kind !== "heads") return;
    for (const revision of heads())
      yield decode({
        repository: "example/project",
        fact: `push-${revision}`,
        revision,
        received_ms: String(params.to),
        windowed: 0,
      });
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

const minute = 60_000;
const day = 24 * 60 * minute;
const sha = (n: number) => n.toString(16).padStart(40, "a");

/** One row of the store: a run or push that names a head, or a merge that names a revision. */
type StoreRow = {
  kind: "heads" | "targets";
  revision: string;
  received: number;
  written: number;
  /** When a read first sees the row: after its write when the row reaches a replica late. */
  visible?: number;
  /**
   * A run's attempt. The store keeps one row of each attempt, the one of its highest action rank,
   * and answers with it; a `dropped` row, which that one outranks, only marks its attempt written.
   */
  attempt?: string;
  dropped?: boolean;
};

type SliceParams = {
  repositories: string[];
  since: number;
  to: number;
  recentFrom: number;
  windowStarts: number[];
  windowEnds: number[];
};

function sliceStore(rows: readonly StoreRow[], reads: Record<string, unknown>[]): StoreReader {
  return async function* (sql, params, decode) {
    if (sql === visibleRepositoriesSql) {
      for (const repository of params.repositories as string[])
        if (repository === "example/project") yield decode({ repository });
      return;
    }
    const kind = sql.match(/^\/\* change-effect: (heads|run-heads|targets) \*\//)?.[1];
    if (kind === undefined) throw new Error(`Unexpected store query: ${sql}`);
    const returned: string[] = [];
    reads.push({ kind, ...params, returned });
    const read = params as unknown as SliceParams;
    const repository = "example/project";
    if (!read.repositories.includes(repository)) return;
    const inWindow = (at: number) =>
      read.windowStarts.some((from, index) => at >= from && at < (read.windowEnds[index] ?? from));
    const visible = rows.filter(
      (row) => row.written < read.to && (row.visible ?? row.written) <= read.to
    );
    if (kind === "run-heads") {
      const attempts = visible.filter((row) => row.attempt !== undefined);
      const touched = new Set(
        attempts.filter((row) => row.written >= read.since).map((row) => row.attempt)
      );
      const kept = new Map<string, StoreRow>();
      for (const row of attempts) {
        if (row.attempt === undefined || row.dropped) continue;
        if (kept.has(row.attempt))
          throw new Error(`The store keeps one row of attempt ${row.attempt}.`);
        kept.set(row.attempt, row);
      }
      for (const [key, row] of kept) {
        if (!touched.has(key)) continue;
        if (read.since === 0 && row.received < read.recentFrom && !inWindow(row.received)) continue;
        const [run_id, attempt] = key.split("/");
        returned.push(row.revision);
        yield decode({
          repository,
          run_id,
          run_attempt: Number(attempt),
          revision: row.revision,
          received_ms: String(row.received),
          windowed: inWindow(row.received) ? 1 : 0,
        });
      }
      return;
    }
    for (const row of visible) {
      if (row.kind !== kind || row.attempt !== undefined || row.written < read.since) continue;
      if (row.received < read.recentFrom && !inWindow(row.received)) continue;
      returned.push(row.revision);
      yield decode({
        repository,
        fact: `delivery-${rows.indexOf(row)}`,
        revision: row.revision,
        received_ms: String(row.received),
        windowed: inWindow(row.received) ? 1 : 0,
      });
    }
  };
}

// Git as a mirror that holds every commit it is asked about. For each mirror refresh it records
// the heads it walks and every revision it is asked about, heads and changes together.
function askingGit() {
  const asked: { heads: string[]; revisions: string[] }[] = [];
  const answer = (stdout: string) => ({ code: 0, stdout, stderr: "" });
  const git: Git = async (args, _signal, input = "") => {
    const lines = input.split("\n").filter((line) => line !== "");
    if (args.includes("clone")) {
      await mkdir(args.at(-1) ?? "", { recursive: true });
      return answer("");
    }
    if (args.includes("symbolic-ref")) return answer("main\n");
    if (args.includes("cat-file")) {
      asked.push({ heads: [], revisions: lines.toSorted() });
      return answer(lines.map((commit) => `${commit} commit\n`).join(""));
    }
    if (args.includes("--stdin")) {
      const last = asked.at(-1);
      if (last) last.heads = lines.toSorted();
      return answer(lines.map((commit) => `${commit}\n`).join(""));
    }
    return answer("");
  };
  return { git, asked };
}

// A read model whose Change effect step reads `rows` at the time each refresh names, and the heads
// and changes each refresh asks the mirror about, or null when it asked none.
async function sliceModel(rows: readonly StoreRow[], windows: Window[] = []) {
  const model = openModel(":memory:", migrations);
  const { git, asked } = askingGit();
  const root = await temp();
  const reads: Record<string, unknown>[] = [];
  const store = sliceStore(rows, reads);
  const setting = { windows, repositories: ["example/project"], failing: false };
  let observedAt = 3;
  return {
    reads,
    setting,
    async refreshAt(at: number) {
      const before = asked.length;
      const step = mirrorStep({
        store: (sql, params, decode, readSignal) => {
          if (setting.failing && sql.startsWith("/* change-effect: run-heads */"))
            throw new Error("the store refused the read");
          return store(sql, params, decode, readSignal);
        },
        git,
        root,
        repositories: setting.repositories,
        windows: setting.windows,
        now: () => at,
      });
      await model.refresh(empty, { from: 1, to: 2, observedAt: observedAt++ }, signal, [step]);
      const last = asked.length > before ? asked.at(-1) : undefined;
      if (!last) return null;
      return {
        heads: last.heads,
        targets: last.revisions.filter((revision) => !last.heads.includes(revision)),
      };
    },
    close: () => model.close(),
  };
}

test("a refresh after a kept read asks the store for what it wrote since then, from 15 minutes before", async () => {
  const t0 = Date.parse("2026-02-01T00:00:00Z");
  const window = { from: t0 - 30 * day, to: t0 - 23 * day };
  const before = t0 - 16 * minute;
  const late = { written: t0 - 14 * minute, visible: t0 + 5 * minute };
  const slice = await sliceModel(
    [
      { kind: "heads", revision: sha(1), received: before, written: before },
      { kind: "heads", revision: sha(2), received: late.written, ...late },
      { kind: "heads", revision: sha(3), attempt: "3/1", received: before, written: before },
      { kind: "heads", revision: sha(4), attempt: "4/1", received: late.written, ...late },
      { kind: "targets", revision: sha(5), received: before, written: before },
      { kind: "targets", revision: sha(6), received: late.written, ...late },
    ],
    [window]
  );
  await slice.refreshAt(t0);
  await slice.refreshAt(t0 + 15 * minute);
  slice.close();
  const asked = {
    repositories: ["example/project"],
    windowStarts: [window.from],
    windowEnds: [window.to],
  };
  const expected = [
    { ...asked, since: 0, to: t0, recentFrom: t0 - 16 * day },
    {
      ...asked,
      since: expect.any(Number),
      to: t0 + 15 * minute,
      recentFrom: t0 + 15 * minute - 16 * day,
    },
  ];
  const returned: Record<string, string[][]> = {
    heads: [[sha(1)], [sha(2)]],
    "run-heads": [[sha(3)], [sha(4)]],
    targets: [[sha(5)], [sha(6)]],
  };
  for (const [kind, revisions] of Object.entries(returned))
    expect(slice.reads.filter((read) => read.kind === kind)).toEqual(
      expected.map((read, index) => ({ kind, ...read, returned: revisions[index] }))
    );
});

test("the heads and merged revisions each refresh asks about equal a full read's at its cutoff", async () => {
  const t0 = Date.parse("2026-02-01T00:00:00Z");
  const window = { from: t0 - 30 * day, to: t0 - 23 * day };
  const rows: StoreRow[] = [
    // Received before every slice and outside the window: never asked.
    { kind: "heads", revision: sha(1), received: t0 - 20 * day, written: t0 - 20 * day },
    // Received inside the window: asked however old it is.
    { kind: "heads", revision: sha(2), received: t0 - 25 * day, written: t0 - 25 * day },
    // Leaves the slice a day after the first refresh.
    { kind: "heads", revision: sha(3), received: t0 - 15 * day, written: t0 - 15 * day },
    // Received again after the first refresh, which moves its latest receipt.
    { kind: "heads", revision: sha(4), received: t0 - 60 * minute, written: t0 - 60 * minute },
    { kind: "heads", revision: sha(4), received: t0 + 10 * minute, written: t0 + 10 * minute },
    // Written before the second refresh, which cannot see it yet.
    {
      kind: "heads",
      revision: sha(5),
      received: t0 + 5 * minute,
      written: t0 + 10 * minute,
      visible: t0 + 20 * minute,
    },
    // Received before the second refresh and written after it.
    { kind: "heads", revision: sha(6), received: t0 + 14 * minute, written: t0 + 16 * minute },
    { kind: "targets", revision: sha(7), received: t0 - 2 * day, written: t0 - 2 * day },
    { kind: "targets", revision: sha(8), received: t0 + minute, written: t0 + 2 * minute },
  ];
  const cutoffs = [
    t0,
    t0 + 15 * minute,
    t0 + 30 * minute,
    t0 + day + 60 * minute,
    t0 + 16 * day + 30 * minute,
  ];
  const kept = await sliceModel(rows, [window]);
  const answers = [];
  for (const cutoff of cutoffs) {
    const incremental = await kept.refreshAt(cutoff);
    const fresh = await sliceModel(rows, [window]);
    const full = await fresh.refreshAt(cutoff);
    fresh.close();
    expect({ cutoff, ...incremental }).toEqual({ cutoff, ...full });
    answers.push(incremental);
  }
  kept.close();
  expect(answers).toEqual([
    { heads: [sha(2), sha(3), sha(4)], targets: [sha(7)] },
    { heads: [sha(2), sha(3), sha(4)], targets: [sha(7), sha(8)] },
    { heads: [sha(2), sha(3), sha(4), sha(5), sha(6)], targets: [sha(7), sha(8)] },
    { heads: [sha(2), sha(4), sha(5), sha(6)], targets: [sha(7), sha(8)] },
    { heads: [sha(2)], targets: [] },
  ]);
});

test("a failed workflow read leaves the next refresh reading from the last kept cutoff", async () => {
  const t0 = Date.parse("2026-02-01T00:00:00Z");
  const slice = await sliceModel([
    { kind: "heads", revision: sha(3), attempt: "3/1", received: t0 - day, written: t0 - day },
    {
      kind: "heads",
      revision: sha(4),
      attempt: "4/1",
      received: t0 - 10 * minute,
      written: t0 - 10 * minute,
      visible: t0 + 5 * minute,
    },
  ]);
  await slice.refreshAt(t0);
  slice.setting.failing = true;
  expect(await slice.refreshAt(t0 + 15 * minute)).toBeNull();
  slice.setting.failing = false;
  const third = await slice.refreshAt(t0 + 30 * minute);
  slice.close();
  expect(
    slice.reads.filter((read) => read.kind === "run-heads").map((read) => read.returned)
  ).toEqual([[sha(3)], [sha(4)]]);
  expect(third?.heads).toEqual([sha(3), sha(4)]);
});

test("a change of the case windows or of the repositories reads the whole slice again", async () => {
  const t0 = Date.parse("2026-02-01T00:00:00Z");
  const window = { from: t0 - 30 * day, to: t0 - 23 * day };
  const slice = await sliceModel(
    [{ kind: "heads", revision: sha(2), received: t0 - 25 * day, written: t0 - 25 * day }],
    [window]
  );
  expect((await slice.refreshAt(t0))?.heads).toEqual([sha(2)]);
  slice.setting.windows = [];
  expect((await slice.refreshAt(t0 + 15 * minute))?.heads).toEqual([]);
  slice.setting.repositories = ["example/project", "example/other"];
  await slice.refreshAt(t0 + 30 * minute);
  slice.close();
  expect(slice.reads.filter((read) => read.kind === "heads").map((read) => read.since)).toEqual([
    0, 0, 0,
  ]);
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

test("a run attempt's head counts by the receipt of the row the store keeps for it, also after another write to the attempt", async () => {
  const start = Date.parse("2026-02-01T00:00:00Z");
  const completed = start - 16 * day + minute;
  const rows: StoreRow[] = [
    {
      kind: "heads",
      revision: sha(93),
      attempt: "93/1",
      received: completed,
      written: completed,
    },
    {
      kind: "heads",
      revision: sha(94),
      attempt: "94/1",
      received: start - day,
      written: start - day,
    },
    {
      kind: "heads",
      revision: sha(93),
      attempt: "93/1",
      dropped: true,
      received: start - day,
      written: start + 5 * minute,
    },
  ];
  const kept = await sliceModel(rows);
  try {
    // The completed row of 93 is in the slice at the first cutoff, and out of it at the second.
    expect(await kept.refreshAt(start)).toEqual({ heads: [sha(93), sha(94)], targets: [] });
    const cutoff = start + 15 * minute;
    const fresh = await sliceModel(rows);
    const full = await fresh.refreshAt(cutoff);
    fresh.close();
    expect(full).toEqual({ heads: [sha(94)], targets: [] });
    expect(await kept.refreshAt(cutoff)).toEqual(full);
    expect(
      kept.reads.filter((read) => read.kind === "run-heads").map((read) => read.returned)
    ).toEqual([[sha(93), sha(94)], [sha(93)]]);
  } finally {
    kept.close();
  }
});

test("a changed attempt replaces its head while other attempts and pushes still contribute", async () => {
  const start = Date.parse("2026-02-01T00:00:00Z");
  const earlier = start - day;
  const later = start + minute;
  const rows: StoreRow[] = [
    {
      kind: "heads",
      revision: sha(1),
      attempt: "10/1",
      received: earlier,
      written: earlier,
    },
    {
      kind: "heads",
      revision: sha(2),
      attempt: "20/1",
      received: earlier,
      written: earlier,
    },
    {
      kind: "heads",
      revision: sha(2),
      attempt: "20/2",
      received: earlier,
      written: earlier,
    },
    {
      kind: "heads",
      revision: sha(3),
      attempt: "30/1",
      received: earlier,
      written: earlier,
    },
    { kind: "heads", revision: sha(3), received: earlier, written: earlier },
    {
      kind: "heads",
      revision: sha(4),
      attempt: "40/1",
      received: earlier,
      written: earlier,
    },
  ];
  const kept = await sliceModel(rows);
  try {
    expect((await kept.refreshAt(start))?.heads).toEqual([sha(1), sha(2), sha(3), sha(4)]);
    const completed: StoreRow[] = [
      { kind: "heads", revision: sha(5), attempt: "10/1", received: later, written: later },
      { kind: "heads", revision: sha(5), attempt: "20/1", received: later, written: later },
      { kind: "heads", revision: sha(5), attempt: "30/1", received: later, written: later },
      { kind: "heads", revision: "", attempt: "40/1", received: start - 17 * day, written: later },
    ];
    for (const row of completed)
      rows[rows.findIndex(({ attempt }) => attempt === row.attempt)] = row;
    expect((await kept.refreshAt(start + 15 * minute))?.heads).toEqual([sha(2), sha(3), sha(5)]);
  } finally {
    kept.close();
  }
});
