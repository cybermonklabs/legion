import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { replicaStatusUnavailable } from "../../../shared/contract";
import { openModel, surfacePreparation } from "../../model";
import { createReader, type Params, type StoreReader } from "../../sources/store";
import {
  readyReplicaProjection,
  replicaStatusRows,
  storeAnswer,
} from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { visibleRepositoriesSql } from "../../sources/visibility";
import type { EffectInput } from "./contract";
import { gitEnvironment, migrations, refresh } from "./index";
import { compare } from "./method";
import { type Git, type MirrorSnapshot, mirrorPath } from "./mirror";
import { type ChangePoint, classifyAttempt, placeHead, readEvidence } from "./source";
import { type MirrorView, mirrorReader, mirrorStep, writeMirror } from "./storage";
import { origin } from "./test-origin";

// These rows run the surface's own refresh, as the server registers it: the settings come from
// the environment, git is the production wrapper around the git binary, and the remote is the
// GitHub address, which the test's git configuration points at a small local repository.
// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const tempRoot = temporaryDirectory("activity-change-effect-refresh", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
const temp = (suffix?: string) => mkdtempSync(join(tempRoot, `${suffix ?? "row"}-`));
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

type Answers = Record<string, unknown[] | ((params: Params) => unknown[])>;

function store(answers: Answers): StoreReader {
  return async function* (sql, params, decode) {
    if (sql === visibleRepositoriesSql) {
      for (const repository of params.repositories as string[]) yield decode({ repository });
      return;
    }
    const name = sql.match(/^\/\* change-effect: ([\w-]+) \*\//)?.[1] ?? "";
    const rows = answers[name];
    if (rows === undefined) throw new Error(`Unexpected store query: ${name}`);
    for (const row of typeof rows === "function" ? rows(params) : rows) yield decode(row);
  };
}

const refreshAnswers = (heads: string[], targets: string[] = [], leaving = false): Answers => {
  const rows = (revisions: string[]) => (params: Params) =>
    revisions.map((revision) => ({
      repository: "example/project",
      fact: `delivery-${revision}`,
      revision,
      received_ms: String(leaving ? params.recentFrom : params.to),
      windowed: 0,
    }));
  return { heads: rows(heads), "run-heads": [], targets: rows(targets) };
};

async function productionRefresh(
  repo: { root: string; remote: string },
  database: string,
  answers: Answers
) {
  const gitconfig = join(repo.root, "redirect.gitconfig");
  // insteadOf sends the GitHub address to the local repository; with it missing, HTTPS is
  // refused instead of reaching the network. A fetch starts no maintenance process after it: on a
  // busy machine each process start costs a row hundreds of milliseconds, and the rows' small
  // mirrors never need one.
  writeFileSync(
    gitconfig,
    `[url "${repo.remote}"]\n\tinsteadOf = https://github.com/example/project.git\n` +
      `[protocol "https"]\n\tallow = never\n[protocol "http"]\n\tallow = never\n` +
      "[maintenance]\n\tauto = false\n"
  );
  const settings: Record<string, string | undefined> = {
    ...versionControlEnvironment(join(repo.root, "refresh-home")),
    GIT_CONFIG_GLOBAL: gitconfig,
    GIT_CONFIG_COUNT: undefined,
    ACTIVITY_DB_PATH: database,
    ACTIVITY_CHANGE_EFFECT_REPOSITORIES: "example/project",
    ACTIVITY_CHANGE_EFFECT_CASES: undefined,
    ACTIVITY_GIT_TOKEN_FILE: undefined,
  };
  const saved = Object.fromEntries(Object.keys(settings).map((name) => [name, process.env[name]]));
  const apply = (values: Record<string, string | undefined>) => {
    for (const [name, value] of Object.entries(values)) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
  };
  apply(settings);
  try {
    const model = openModel(database, migrations);
    const steps = refresh(store(answers));
    await model.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal, steps);
    return model;
  } finally {
    apply(saved);
  }
}

const place = (
  head: string,
  change: ChangePoint,
  view: MirrorView | null,
  created: number | null = null
) => classifyAttempt({ head, created, pulls: [] }, "push", change, view, new Map(), new Map());

/**
 * A stand-in for the test origin and its git, for a row whose facts are the store's answers and
 * not the mirror's ancestry: it answers each git call of a mirror refresh at once, with main one
 * commit long and every commit asked about held. A real origin and mirror start about ten git
 * processes a refresh, which on a busy machine took seconds of the row's time.
 */
function standInOrigin() {
  const [main, pull, synced] = ["1".repeat(40), "7".repeat(40), "8".repeat(40)] as const;
  const git: Git = async (args, _signal, input = "") => {
    const asked = input.split("\n").filter((line) => line !== "");
    let stdout = "";
    if (args.includes("clone")) mkdirSync(args.at(-1) ?? "", { recursive: true });
    else if (args.includes("symbolic-ref")) stdout = "main\n";
    else if (args.includes("for-each-ref")) {
      // With %(HEAD) in the format, a star marks the branch that HEAD names.
      const current = args.some((arg) => arg.includes("%(HEAD)")) ? "* " : "";
      stdout = `${current}${main} refs/heads/main\n`;
    } else if (args.includes("cat-file")) {
      stdout = asked.map((commit) => `${commit} commit\n`).join("");
    } else if (args.includes("rev-list")) {
      stdout = [...new Set([main, ...asked])].map((commit) => `${commit}\n`).join("");
    }
    return { code: 0, stdout, stderr: "" };
  };
  return { git, remote: "file:///no-origin", pull, synced };
}

test(
  "a Change Effect failure receipt cannot verify the saved workflow heads",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = standInOrigin();
    const repository = "example/project";
    const hour = 3_600_000;
    const from = Date.parse("2026-01-02T00:00:00Z");
    const cut = (hours: number) => ({
      from,
      to: from + hours * hour,
      observedAt: from + hours * hour,
    });
    let phase: "unverified" | "refused" | "healthy" = "unverified";
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        const headers = { "X-ClickHouse-Server-Display-Name": "change-effect-fixture" };
        let rows: object[] = [];
        if (sql.includes("FROM events.activity_replica_status_v1"))
          rows = [
            { ...readyReplicaProjection, github_ci: phase === "unverified" ? "unknown" : "ready" },
          ];
        else if (sql.includes("FROM system.replicas")) rows = replicaStatusRows(sql);
        else if (sql === visibleRepositoriesSql) rows = [{ repository }];
        else if (sql.startsWith("/* change-effect: run-heads */")) {
          if (phase === "refused")
            return new Response("Code: 497. ACCESS_DENIED", {
              status: 403,
              headers: { ...headers, "X-ClickHouse-Exception-Code": "497" },
            });
          rows = [
            {
              repository,
              run_id: phase === "unverified" ? "7" : "8",
              run_attempt: 1,
              revision: phase === "unverified" ? repo.pull : repo.synced,
              received_ms: from + hour,
              windowed: 0,
            },
          ];
        }
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
      },
    });
    const read = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
    const model = openModel(":memory:", migrations);
    const sources = { ...empty, proveReplica: read.proveReplica };
    const steps = [
      mirrorStep({
        store: read,
        git: repo.git,
        root: await temp(),
        repositories: [repository],
        windows: [],
        remote: () => repo.remote,
      }),
    ];
    const heads = model.db.query("SELECT run, revision FROM change_effect_run_heads ORDER BY run");
    const receipt = model.db.query("SELECT error FROM change_effect_mirrors WHERE repository = ?");
    const notice = model.db.query("SELECT state FROM coverage WHERE source = ? AND detail = ?");
    const proof = model.db.query("SELECT replica_proof_generation_id AS stamp FROM generation");
    try {
      const initial = await model.refresh(sources, cut(2), signal, steps);
      expect(heads.values()).toEqual([["7", repo.pull]]);
      expect(receipt.get(repository)).toEqual({ error: null });
      expect(notice.get("events.ci_runs", replicaStatusUnavailable)).toEqual({ state: "unknown" });
      expect(proof.get()).toEqual({ stamp: null });

      phase = "refused";
      const retained = await model.refresh(sources, cut(3), signal, steps);
      expect(retained.id).not.toBe(initial.id);
      expect(heads.values()).toEqual([["7", repo.pull]]);
      expect(receipt.get(repository)).toEqual({ error: expect.stringContaining("run heads") });
      expect(surfacePreparation(model.db, "change-effect")?.generation).toBe(initial.id);
      expect(notice.get("events.ci_runs", replicaStatusUnavailable)).toEqual({ state: "unknown" });
      expect(proof.get()).toEqual({ stamp: null });

      phase = "healthy";
      const recovered = await model.refresh(sources, cut(4), signal, steps);
      expect(heads.values()).toEqual([["8", repo.synced]]);
      expect(receipt.get(repository)).toEqual({ error: null });
      expect(notice.get("events.ci_runs", replicaStatusUnavailable)).toBeNull();
      expect(proof.get()).toEqual({ stamp: expect.stringContaining(recovered.id) });
    } finally {
      model.close();
      await upstream.stop(true);
    }
  },
  gitRowGuardMs
);

test(
  "the production refresh places a head that the mirror holds but no ref names",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin(await temp());
    const data = await temp();
    (await productionRefresh(repo, join(data, "first.sqlite"), refreshAnswers([]))).close();
    // The pull request is force-pushed: the mirror keeps the old head's commit, and after the
    // next fetch no ref reaches it.
    await repo.run("switch", "-q", "-c", "repush", repo.merged);
    await repo.run("update-ref", "refs/pull/7/head", await repo.commit("pull request head, again"));
    await repo.run("switch", "-q", "main");
    const model = await productionRefresh(
      repo,
      join(data, "second.sqlite"),
      refreshAnswers([repo.pull])
    );
    const refs = await repo.git(
      [
        "-C",
        mirrorPath(join(data, "change-effect-mirrors"), "example/project"),
        "for-each-ref",
        "--contains",
        repo.pull,
      ],
      signal
    );
    expect(refs.stdout).toBe("");
    const view = mirrorReader(model.db)(
      "example/project",
      repo.second,
      [repo.pull],
      ["main", "repush", "gone"]
    );
    expect(view?.heads.get(repo.pull)?.contained).toBe(2);
    // The refresh stores each branch's tip at the fetch; a read gets the asked branches only.
    expect([...(view?.tips ?? [])].toSorted()).toEqual([
      ["main", repo.merged],
      ["repush", await repo.run("rev-parse", "repush")],
    ]);
    // They are stored with the time the fetch began, before the mirror's own stamp.
    expect(view?.tipsAt).toBeLessThanOrEqual(view?.fetchedAt ?? 0);
    expect(view?.tipsAt).toBeGreaterThan(0);
    model.close();
  },
  gitRowGuardMs
);

test(
  "a position stored before a rewrite of the default branch does not place a head after it",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin(await temp());
    const database = join(await temp(), "activity.sqlite");
    (await productionRefresh(repo, database, refreshAnswers([repo.merged], [], true))).close();
    // main is rewritten to a history that shares no commit with the old one.
    const rewritten = "refs/heads/rewritten";
    const [, newSecond, , newTip] = await repo.importCommits(
      ["new first", "new second", "new third", "new fourth"].map((message) => ({
        ref: rewritten,
        message,
      })),
      [rewritten]
    );
    if (!newSecond || !newTip) throw new Error("Missing revisions in the rewritten history.");
    await repo.run("update-ref", "refs/heads/main", newTip, repo.merged);
    const change: ChangePoint = {
      revision: newSecond,
      branch: "main",
      at: 0,
      number: null,
      landed: null,
    };

    let model = await productionRefresh(repo, database, refreshAnswers([newTip]));
    let view = mirrorReader(model.db)("example/project", newSecond, [repo.merged, newTip]);
    expect(place(repo.merged, change, view)).toBe("unknown");
    expect(place(newTip, change, view)).toBe("contains");
    model.close();

    // Asked again, the old head is placed against the new history.
    model = await productionRefresh(repo, database, refreshAnswers([repo.merged]));
    view = mirrorReader(model.db)("example/project", newSecond, [repo.merged]);
    expect(place(repo.merged, change, view)).toBe("lacks");
    model.close();
  },
  gitRowGuardMs
);

test(
  "a change merged into a release branch is placed by its own ancestry, not the default branch",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin(await temp());
    const release = "refs/heads/release";
    const fix = "refs/heads/fix";
    const [, , merge, later] = await repo.importCommits(
      [
        { ref: release, message: "release work", from: repo.first },
        { ref: fix, message: "fix", from: ":1" },
        { ref: release, message: "merge fix into release", from: ":1", merge: ":2" },
        { ref: release, message: "later release work" },
      ],
      [fix]
    );
    if (!merge || !later) throw new Error("Missing revisions in the release history.");
    const change: ChangePoint = {
      revision: merge,
      branch: "release",
      at: 0,
      number: null,
      landed: null,
    };
    const heads = [merge, later, repo.merged];
    const database = join(await temp(), "activity.sqlite");

    const model = await productionRefresh(repo, database, refreshAnswers(heads, [merge]));
    const view = mirrorReader(model.db)("example/project", merge, heads);
    expect(place(merge, change, view)).toBe("contains");
    expect(place(later, change, view)).toBe("contains");
    expect(place(repo.merged, change, view)).toBe("lacks");
    model.close();

    // Control: without the store naming the merge as a change, only the revision itself places.
    const unchecked = await productionRefresh(
      repo,
      join(await temp(), "activity.sqlite"),
      refreshAnswers(heads)
    );
    const blind = mirrorReader(unchecked.db)("example/project", merge, heads);
    expect(place(merge, change, blind)).toBe("contains");
    expect(place(later, change, blind)).toBe("unknown");
    unchecked.close();
  },
  gitRowGuardMs
);

test(
  "a baseline run whose revision already holds the change is not counted as a run from before it",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin(await temp());
    const changeMs = Date.parse("2026-01-02T00:00:00Z");
    const hour = 3_600_000;
    const at = (offset: number) => String(changeMs + offset);
    // Before the merge: a merge-queue run of the change revision itself, a run of a branch that
    // already merged it, and a run from before it.
    const baselineRuns = [
      [repo.merged, "500000", 0, at(-2 * hour), []],
      [repo.synced, "600000", 0, at(-2 * hour), []],
      [repo.second, "800000", 0, at(-2 * hour), []],
    ];
    const comparisonRuns = [[repo.merged, "400000", 0, at(hour), []]];
    const answers: Answers = {
      ...refreshAnswers([...baselineRuns, ...comparisonRuns].map(([head]) => String(head))),
      changes: [],
      "push-destination": [
        { id: "42", revision: repo.merged, at_ms: at(5_000), through_ms: at(6_000) },
      ],
      "workflow-duration": [
        {
          cohort: "baseline",
          total: "3",
          attempts: baselineRuns,
          workflow_ids: ["9"],
          first_ms: at(-2 * hour),
          last_ms: at(-2 * hour),
          through_ms: at(6_000),
          unplaced: "0",
        },
        {
          cohort: "comparison",
          total: "1",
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
    };
    const model = await productionRefresh(repo, join(await temp(), "activity.sqlite"), answers);
    const input: EffectInput = {
      repository: "example/project",
      changeKind: "merge",
      changeAt: "2026-01-02T00:00:00Z",
      revision: repo.merged,
      destination: "refs/heads/main",
      metric: "workflow-duration",
      workflow: ".github/workflows/check.yaml",
      workflowEvent: "push",
      workflowBranch: "main",
      baseline: { from: "2026-01-01T00:00:00Z", to: "2026-01-02T00:00:00Z" },
      comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-03T00:00:00Z" },
      cutoff: "2026-01-03T00:10:00Z",
      criteria: {
        medianPercent: 75,
        medianMinutes: null,
        minSamples: 20,
        maxMissingPercent: 10,
        sourceKind: "reader",
        source: null,
      },
    };
    const evidence = await readEvidence(store(answers), input, signal, {
      mirror: mirrorReader(model.db),
      dispatchOrigin: null,
    });
    model.close();
    expect(evidence.baseline).toEqual({ total: 1, failed: 0, samples: [800000] });
    expect(evidence.comparison).toEqual({ total: 1, failed: 0, samples: [400000] });
  },
  gitRowGuardMs
);

test(
  "a pull request run counts from when its own base took the change, not the merge into another",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin(await temp());
    const changeMs = Date.parse("2026-01-02T00:00:00Z");
    const minute = 60_000;
    const at = (offset: number) => String(changeMs + offset);
    // Pull request #24 merges into release at 00:00; main takes release at 01:30.
    await repo.run("switch", "-q", "-c", "release", repo.merged);
    await repo.commit("release work");
    await repo.run("switch", "-q", "-c", "fix");
    await repo.commit("fix");
    await repo.run("switch", "-q", "release");
    await repo.run("merge", "-q", "--no-ff", "-m", "merge fix into release", "fix");
    const change = await repo.run("rev-parse", "HEAD");
    await repo.run("switch", "-q", "main");
    await repo.run("merge", "-q", "--no-ff", "-m", "merge release into main", "release");
    const mainTip = await repo.run("rev-parse", "HEAD");
    await repo.run("branch", "-q", "-D", "fix");
    // Pull request #30 targets main; its head, `pull`, never took the change. The reader asks
    // about the change on main, where it arrived in `mainTip`.
    const comparisonRuns = (created: number) =>
      Array.from({ length: 20 }, () => [repo.pull, "600000", 0, at(created), ["30"]]);
    const baselineRuns = Array.from({ length: 20 }, () => [
      repo.merged,
      "1000000",
      0,
      at(-2 * 60 * minute),
      [],
    ]);
    const heads = [repo.merged, repo.pull, mainTip, change];
    const model = await productionRefresh(
      repo,
      join(await temp(), "activity.sqlite"),
      refreshAnswers(heads, [change])
    );
    const input: EffectInput = {
      repository: "example/project",
      changeKind: "merge",
      number: 24,
      changeAt: "2026-01-02T00:00:00Z",
      revision: mainTip,
      destination: "refs/heads/main",
      metric: "workflow-duration",
      workflow: ".github/workflows/check.yaml",
      workflowEvent: "pull_request",
      workflowBranch: "",
      baseline: { from: "2026-01-01T00:00:00Z", to: "2026-01-02T00:00:00Z" },
      comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-03T00:00:00Z" },
      cutoff: "2026-01-03T00:10:00Z",
      criteria: {
        medianPercent: 75,
        medianMinutes: null,
        minSamples: 20,
        maxMissingPercent: 10,
        sourceKind: "reader",
        source: null,
      },
    };
    const mainReceipt = {
      branch: "main",
      before: repo.merged,
      after: mainTip,
      at_ms: at(90 * minute),
    };
    const measure = async (created: number, receipts: unknown[], from = at(minute)) => {
      const window = (cohort: string, attempts: unknown[], first: number) => ({
        cohort,
        total: "20",
        attempts,
        workflow_ids: ["9"],
        first_ms: at(first),
        last_ms: at(first),
        through_ms: at(25 * 60 * minute),
        unplaced: "0",
      });
      const answers: Answers = {
        changes: [
          {
            number: "24",
            merge_ms: at(0),
            revision: change,
            base: "release",
            latest_transition: "closed",
            title: "Fix",
            body: "",
            branch: "fix",
            through_ms: at(minute),
          },
        ],
        "push-destination": [
          { id: "43", revision: mainTip, at_ms: at(90 * minute), through_ms: at(91 * minute) },
        ],
        "workflow-duration": [
          window("baseline", baselineRuns, -2 * 60 * minute),
          window("comparison", comparisonRuns(created), created),
        ],
        capture: [
          {
            baseline_before: at(-25 * 60 * minute),
            baseline_first: at(-23 * 60 * minute),
            baseline_last: at(-60 * minute),
            baseline_gap: String(2 * 60 * minute),
            baseline_after: at(1_000),
            comparison_before: at(30_000),
            comparison_first: at(60 * minute),
            comparison_last: at(23 * 60 * minute),
            comparison_gap: String(2 * 60 * minute),
            comparison_after: at(24 * 60 * minute + minute),
          },
        ],
        "pull-bases": [{ number: "30", bases: ["main"] }],
        "branch-pushes": receipts,
      };
      const asked = {
        ...input,
        comparison: { from: new Date(Number(from)).toISOString(), to: input.comparison.to },
      };
      const evidence = await readEvidence(store(answers), asked, signal, {
        mirror: mirrorReader(model.db),
        dispatchOrigin: null,
      });
      return { containment: evidence.containment, verdict: compare(asked, evidence).verdict };
    };

    // Six minutes after the merge into release, main did not hold the change yet.
    const early = await measure(6 * minute, [mainReceipt]);
    expect(early.containment).toEqual({ contains: 0, lacks: 0, unknown: 20 });
    expect(early.verdict).not.toBe("met");
    // The rest start after the destination saw main take the change at 01:30.
    const afterArrival = at(91 * minute);
    // Without a receipt of main holding the change, its time is unknown.
    expect((await measure(120 * minute, [], afterArrival)).containment).toEqual({
      contains: 0,
      lacks: 0,
      unknown: 20,
    });
    // A push run on main whose revision lacks the change says nothing about it, so three minutes
    // after main took the change is still inside the margin.
    const lacking = {
      branch: "main",
      before: repo.second,
      after: repo.merged,
      at_ms: at(30 * minute),
    };
    expect((await measure(93 * minute, [lacking, mainReceipt], afterArrival)).containment).toEqual({
      contains: 0,
      lacks: 0,
      unknown: 20,
    });
    // Without evidence that closes main's state after it took the change, the runs stay unknown:
    // the mirror's tip was fetched after the cutoff.
    expect((await measure(96 * minute, [lacking, mainReceipt], afterArrival)).containment).toEqual({
      contains: 0,
      lacks: 0,
      unknown: 20,
    });
    // Control: a later push that moves main on from that revision closes it, and six minutes
    // after main took the change the same runs tested it.
    const onward = { branch: "main", before: mainTip, after: repo.second, at_ms: at(200 * minute) };
    expect(await measure(96 * minute, [lacking, mainReceipt, onward], afterArrival)).toEqual({
      containment: { contains: 20, lacks: 0, unknown: 0 },
      verdict: "met",
    });
    // A later push of main back to a revision without the change resets it: runs from five
    // minutes after that push are not placed by their base.
    const reset = { branch: "main", before: mainTip, after: repo.merged, at_ms: at(100 * minute) };
    expect(
      (await measure(111 * minute, [lacking, mainReceipt, reset], afterArrival)).containment
    ).toEqual({ contains: 0, lacks: 0, unknown: 20 });
    model.close();
  },
  gitRowGuardMs
);

test(
  "more changes off the default branch than one word of bits are each placed by their own ancestry",
  async () => {
    useRowGuard(gitRowGuardMs);
    const repo = await origin(await temp());
    const changes = await repo.importCommits(
      Array.from({ length: 40 }, (_, index) => ({
        ref: "refs/heads/release",
        message: `release ${index}`,
        from: index === 0 ? repo.first : undefined,
      }))
    );
    const reach = [9, 33, 39];
    const heads = [...reach.map((index) => changes[index] ?? ""), repo.merged];
    const model = await productionRefresh(
      repo,
      join(await temp(), "activity.sqlite"),
      refreshAnswers(heads, changes)
    );
    const read = mirrorReader(model.db);
    const wrong: string[] = [];
    for (const [index, change] of changes.entries()) {
      const point: ChangePoint = {
        revision: change,
        branch: "release",
        at: 0,
        number: null,
        landed: null,
      };
      const view = read("example/project", change, heads);
      for (const [at, head] of heads.entries()) {
        const expected = index <= (reach[at] ?? -1) ? "contains" : "lacks";
        const placed = place(head, point, view);
        if (placed !== expected) wrong.push(`change ${index}, head ${at}: ${placed}`);
      }
    }
    model.close();
    expect(wrong).toEqual([]);
  },
  gitRowGuardMs
);

test("the git token is one more config entry after any the host already sets", () => {
  const host = {
    PATH: "/usr/bin",
    GIT_CONFIG_COUNT: "1",
    GIT_CONFIG_KEY_0: "url.file:///mirror.insteadOf",
    GIT_CONFIG_VALUE_0: "https://github.com/",
  };
  expect(gitEnvironment(host, "")).toBe(host);
  expect(gitEnvironment(host, "secret")).toMatchObject({
    ...host,
    GIT_CONFIG_COUNT: "2",
    GIT_CONFIG_KEY_1: "http.https://github.com/.extraheader",
    GIT_CONFIG_VALUE_1: `AUTHORIZATION: basic ${Buffer.from("x-access-token:secret").toString("base64")}`,
  });
  expect(gitEnvironment({ PATH: "/usr/bin" }, "secret")).toMatchObject({
    GIT_CONFIG_COUNT: "1",
    GIT_CONFIG_KEY_0: "http.https://github.com/.extraheader",
  });
});

test("a database from before the second migration takes it, and its old rows are not current", async () => {
  const database = join(await temp(), "activity.sqlite");
  const before = openModel(database, migrations.slice(0, 1));
  before.db
    .query("INSERT INTO change_effect_heads VALUES ('example/project', ?, 3, 3)")
    .run("a".repeat(40));
  before.close();
  const after = openModel(database, migrations);
  const chain = ["1", "2", "3"].map((digit) => digit.repeat(40));
  after.db.transaction(() =>
    writeMirror(after.db, {
      repository: "example/project",
      snapshot: {
        repository: "example/project",
        branch: "main",
        chain,
        bytes: 1,
        fetchedAt: 10,
        heads: [
          { head: "b".repeat(40), contained: 3, checked: 3, tip: chain[2] ?? null, targets: [] },
        ],
        targets: [],
      },
    })
  )();
  const view = mirrorReader(after.db)("example/project", chain[1] ?? "", [
    "a".repeat(40),
    "b".repeat(40),
  ]);
  expect(view?.heads.get("a".repeat(40))).toMatchObject({ contained: 3, current: false });
  expect(view?.heads.get("b".repeat(40))).toMatchObject({
    contained: 3,
    current: true,
    present: true,
  });
  after.close();
});

test("one read sees one refresh, even when a refresh publishes between its statements", async () => {
  const database = join(await temp(), "activity.sqlite");
  const writer = openModel(database, migrations);
  const chain = (prefix: string) =>
    Array.from({ length: 10 }, (_, index) => `${prefix}${index}`.padEnd(40, "0"));
  const publish = (history: string[], heads: MirrorSnapshot["heads"], fetchedAt: number) =>
    writer.db.transaction(() =>
      writeMirror(writer.db, {
        repository: "example/project",
        snapshot: {
          repository: "example/project",
          branch: "main",
          chain: history,
          bytes: 1,
          fetchedAt,
          heads,
          targets: [],
        },
      })
    )();
  const original = chain("c");
  const rewritten = chain("d");
  const change = original[4] ?? "";
  const head = "f".repeat(40);
  const point: ChangePoint = {
    revision: change,
    branch: "main",
    at: 0,
    number: null,
    landed: null,
  };
  // Before the rewrite the mirror holds no such head; after it the change is gone from main.
  publish(original, [], 10);
  const reader = new Database(database, { readonly: true, strict: true });
  const read = () => mirrorReader(reader)("example/project", change, [head]);
  const before = read();

  // The rewritten history is published right after the read finds the change's position.
  const query = reader.query.bind(reader);
  let published = false;
  reader.query = ((sql: string) => {
    const statement = query(sql);
    if (published || !sql.includes("FROM change_effect_chain WHERE")) return statement;
    return new Proxy(statement, {
      get(target, key) {
        if (key !== "get") return Reflect.get(target, key, target);
        return (...values: unknown[]) => {
          const row: unknown = Reflect.apply(target.get, target, values);
          published = true;
          publish(
            rewritten,
            [{ head, contained: 7, checked: 10, tip: rewritten[9] ?? null, targets: [] }],
            20
          );
          return row;
        };
      },
    });
  }) as unknown as typeof reader.query;
  const during = read();
  reader.query = query;
  const after = read();

  expect(published).toBe(true);
  expect(after).not.toEqual(before);
  expect(during).toEqual(before);
  expect([before, during, after].map((view) => placeHead(head, point, view))).toEqual([
    "unknown",
    "unknown",
    "unknown",
  ]);
  reader.close();
  writer.close();
});
