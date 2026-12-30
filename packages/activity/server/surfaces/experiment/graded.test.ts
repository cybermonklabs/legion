import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { routeRunner } from "../../http";
import {
  type Model,
  migrate,
  openModel,
  type SurfaceStepContext,
  surfaceStepBudgetMs,
} from "../../model";
import {
  prepareSurfaces,
  surfaceGenerationRead,
  surfacePreparation,
  writeSurfaces,
} from "../../model/surface-steps";
import { cutHostsSql } from "../../sources/cut-guard";
import {
  createReader,
  type Params,
  type StoreReader,
  StoreResponseError,
} from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { experimentSchema, type GradeFailure } from "./contract";
import { gradesSurface, gradesSurfaceOf } from "./grades";
import { migrations, refresh, routes } from "./index";
import { withSettings } from "./settings.fixture";
import { experimentSurface } from "./storage";

const at = (iso: string) => Date.parse(iso);
const hour = 3_600_000;
const from = at("2026-12-26T12:00:00Z");
const to = at("2026-12-27T12:00:00Z");

describe("the Experiment route's grades, whatever a kept read model holds", () => {
  const window = { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
  const day = { from: at(window.from), to: at(window.to) };
  const experiments = ["linux-exp-one", "exp-one"] as const;
  const owners = ["acme", undefined] as const;
  const legacyCommits = ["legacy-before-window", "legacy-in-window"] as const;

  function routeModel(end = day.to) {
    const model = openModel(":memory:", migrations);
    model.db.run(
      `UPDATE generation SET id = 'g', start_at = ?1, end_at = ?2, observed_at = ?2 + 300000,
        published_at = ?2 + 300000, session_spans_generation_id = 'g',
        work_sums_generation_id = 'g', uncounted_work_generation_id = 'g'`,
      [day.from, end]
    );
    for (const [index, experiment] of experiments.entries()) {
      model.db.run(
        `INSERT INTO experiment_memberships
           VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, '["experiment_path"]')`,
        [experiment, `s${index}`, day.from]
      );
      model.db.run("INSERT INTO session_spans VALUES ('box-1', ?, ?, ?)", [
        `s${index}`,
        day.from,
        end,
      ]);
    }
    model.db.run("INSERT INTO experiment_read_hosts VALUES ('box-1')");
    return Object.assign(model, { [Symbol.dispose]: () => model.close() });
  }

  const signedGrades = (db: Database) =>
    db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions,
         proofs, links, points, registered)
       VALUES ('acme/linux-exp-one', 'run-1', ?1, ?3, ?3, 4071, 4080, 4075, 7, 1),
         ('acme/linux-exp-one', 'run-2', ?2, ?4, ?4, 4213, 4220, 4216, 9, 1)`,
      [legacyCommits[0], legacyCommits[1], day.from - 6 * hour, day.from + 9 * hour]
    );
  const prepared = (
    db: Database,
    surface: string,
    generation: string | null,
    reason: string | null = null
  ) =>
    db.run("INSERT INTO surface_preparations VALUES (?, ?, ?, NULL, ?, ?)", [
      surface,
      generation,
      generation === null ? null : day.to,
      generation === null ? day.to : null,
      reason,
    ]);
  const keptPreparation = (db: Database) => {
    prepared(db, gradesSurface, "g");
    signedGrades(db);
  };
  const states: Record<string, (db: Database) => void> = {
    "no grade data": () => undefined,
    "signed rows and no preparation": signedGrades,
    "signed rows and a preparation the removed raw-table grades step kept": (db) => {
      prepared(db, "experiment-grades", "g");
      signedGrades(db);
    },
    "signed rows and a kept preparation of the grades' surface": keptPreparation,
    "signed rows and a failed preparation of the grades' surface": (db) => {
      prepared(db, gradesSurface, null, "a made-up failure of a removed step");
      signedGrades(db);
    },
  };

  function withOwner<T>(owner: string | undefined, run: () => T): T {
    if (owner !== undefined)
      return withSettings({ ACTIVITY_EXPERIMENT_REPOSITORY_OWNER: owner }, run);
    const saved = process.env.ACTIVITY_EXPERIMENT_REPOSITORY_OWNER;
    delete process.env.ACTIVITY_EXPERIMENT_REPOSITORY_OWNER;
    try {
      return run();
    } finally {
      if (saved !== undefined) process.env.ACTIVITY_EXPERIMENT_REPOSITORY_OWNER = saved;
    }
  }

  async function answer(
    model: Model,
    experiment: string,
    owner: string | undefined,
    project?: string,
    selected = window
  ) {
    const dependencies: Pick<SurfaceDependencies, "model"> = { model };
    const runner = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: project ?? "" }, () =>
      withOwner(owner, () => routeRunner(routes(dependencies as SurfaceDependencies)))
    );
    const result = await runner.run(
      new Request(
        `http://activity/api/experiment?experiment=${experiment}&from=${selected.from}&to=${selected.to}`
      ),
      "test",
      new AbortController().signal
    );
    const body = String(result.body);
    const read = result.status === 200 ? experimentSchema.parse(JSON.parse(body)) : null;
    return {
      status: result.status,
      sessions: read?.total.sessions,
      graded: read?.graded,
      source: read?.sources.grades,
      sources: read?.sources,
      notes: read?.notes,
      shown: legacyCommits.filter((commit) => body.includes(commit)),
    };
  }

  test("signed grade rows never reach the answer, under any preparation the model keeps", async () => {
    const answers = [];
    for (const [state, plant] of Object.entries(states)) {
      using model = routeModel();
      plant(model.db);
      const rows = model.db
        .query<{ n: number }, []>(
          "SELECT count(*) AS n FROM experiment_grades WHERE registered = 1"
        )
        .get()?.n;
      answers.push({ state, rows, ...(await answer(model, "linux-exp-one", "acme")) });
    }
    const [unread] = answers;
    expect(unread?.graded?.reason?.trim()).toBeTruthy();
    expect(unread?.graded).toMatchObject({
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
    });
    expect(answers).toEqual(
      Object.keys(states).map((state) => ({
        state,
        rows: state === "no grade data" ? 0 : 2,
        status: 200,
        sessions: 1,
        graded: unread?.graded,
        notes: unread?.notes,
        source: unread?.source,
        sources: unread?.sources,
        shown: [],
      }))
    );
  });

  test("the grades are the same for any repository owner setting and any experiment ID", async () => {
    using model = routeModel();
    keptPreparation(model.db);
    const answers = [];
    for (const experiment of experiments)
      for (const owner of owners)
        answers.push({ experiment, owner, ...(await answer(model, experiment, owner)) });
    const unread = await (async () => {
      using fresh = routeModel();
      return answer(fresh, "linux-exp-one", "acme");
    })();
    expect(
      answers.map(({ experiment, owner, status, sessions, graded, shown }) => ({
        experiment,
        owner,
        status,
        sessions,
        graded,
        shown,
      }))
    ).toEqual(
      experiments.flatMap((experiment) =>
        owners.map((owner) => ({
          experiment,
          owner,
          status: 200,
          sessions: 1,
          graded: unread.graded,
          shown: [],
        }))
      )
    );
  });

  const project = "FIXTURE";
  const launch = "linux-exp-one";
  const repo = "different-owner/different-repository";
  const week = 168 * hour;
  const observe = day.to + 2 * hour;
  const cut = { ...day, previous: null, observedAt: observe };
  const coverage = (fields: Record<string, unknown> = {}) => ({
    kind: "coverage",
    project,
    measure: "boot",
    experiment_id: launch,
    run_key: "saved-run",
    state: "complete",
    reason: null,
    covered_from: day.from - week,
    covered_until: day.to,
    listed_at: day.to,
    repository_id: null,
    repo: null,
    branch: null,
    commit: null,
    release_slug: null,
    release_commit: null,
    run_id: null,
    run_attempt: null,
    pushed_at: null,
    graded_at: null,
    loaded_at: null,
    decision_url: null,
    grade_failed: null,
    checked: {},
    totals: {},
    evidence: {},
    ...fields,
  });
  // One workflow run for each fixture commit name, quoted as the store quotes a 64-bit integer.
  const runOf = (commit: string) => String(Bun.hash.crc32(commit) + 1);
  const grade = (commit: string, pushed: number, functions: number, points: number) =>
    coverage({
      kind: "grade",
      state: "graded",
      covered_from: null,
      covered_until: null,
      listed_at: null,
      repository_id: "4001",
      repo,
      branch: "topic",
      commit,
      release_slug: "v1",
      release_commit: "release-v1",
      run_id: runOf(commit),
      run_attempt: 1,
      pushed_at: String(pushed),
      graded_at: String(pushed + hour),
      loaded_at: String(pushed + 2 * hour),
      grade_failed: 0,
      checked: {
        "built.functions": functions,
        "built.proofs": functions + 10,
        "built.links": functions + 20,
        points,
      },
      totals: { functions: 9000, proofs: 9000, links: 9000, points: 90 },
      evidence: { build: "ok", collector: "ok" },
    });
  const standIn = (
    reply: (params: Params) => Record<string, unknown>[],
    reads: { sql: string; params: Params }[] = []
  ): StoreReader =>
    async function* (sql, params, decode) {
      reads.push({ sql, params });
      expect([...new Set(sql.match(/\bevents\s*\.\s*\w+/gi))]).toEqual([
        "events.experiment_grade_facts_scoped",
      ]);
      expect(params.project).toBe(project);
      expect(Object.keys(params).sort()).toEqual(["experiment_id", "project", "since", "until"]);
      expect(Number(params.since) % hour).toBe(0);
      expect(Number(params.until) % hour).toBe(0);
      expect(Number(params.until) - Number(params.since)).toBeGreaterThan(0);
      expect(Number(params.until) - Number(params.since)).toBeLessThanOrEqual(week);
      if (params.experiment_id !== launch) return;
      for (const row of reply(params)) yield decode(row);
    };
  const listed = (grades: Record<string, unknown>[]) => (params: Params) => [
    coverage(),
    ...grades.filter(
      (row) =>
        Number(row.pushed_at) >= Number(params.since) &&
        Number(row.pushed_at) < Number(params.until)
    ),
  ];
  async function publish(
    db: Database,
    store: StoreReader,
    generation = "g",
    observedAt = observe,
    budgetMs = 2_000,
    requested = cut
  ) {
    const steps = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: project }, () =>
      refresh(store).filter((step) => step.surface.startsWith("experiment-grade"))
    );
    const prepared = await prepareSurfaces(
      db,
      surfaceGenerationRead(db, "experiment_memberships"),
      steps,
      { ...requested, observedAt },
      new AbortController().signal,
      budgetMs
    );
    writeSurfaces(db, prepared, generation, observedAt, budgetMs);
  }

  test("lists exact push times and keeps the prior run separate for a trimmed window", async () => {
    using model = routeModel();
    signedGrades(model.db);
    const reads: { sql: string; params: Params }[] = [];
    await publish(
      model.db,
      standIn(
        listed([
          grade("last-before", day.from + 999, 10, 1),
          grade("first-in", day.from + 1000, 20, 2),
          grade("last-in", day.from + 1001, 29, 4),
          grade("at-end", day.from + 1002, 500, 9),
        ]),
        reads
      )
    );
    const response = await answer(model, launch, "configured-wrong-owner", project, {
      from: "2026-12-26T00:00:00.999999999Z",
      to: "2026-12-26T00:00:01.002Z",
    });
    expect(response.status).toBe(200);
    expect(response.graded).toMatchObject({
      scoped: true,
      repositories: [
        {
          repo,
          before: { commit: "last-before" },
          grades: [
            { commit: "first-in", functions: 20, proofs: 30, links: 40, points: 2 },
            { commit: "last-in", functions: 29, proofs: 39, links: 49, points: 4 },
          ],
          added: { functions: 19, points: 3, coversWindow: true },
        },
      ],
      functionsAdded: 19,
      pointsAdded: 3,
      coversWindow: true,
    });
    expect(response.shown).toEqual([]);
    expect(response.source).toEqual({
      observedAt: new Date(observe).toISOString(),
      version: window.to,
      publishedAt: window.to,
      reason: null,
      refreshReason: null,
    });
    expect(
      reads
        .filter(({ params }) => params.experiment_id === launch)
        .map(({ params }) => [Number(params.since), Number(params.until)])
        .sort((a, b) => (a[0] ?? 0) - (b[0] ?? 0))
    ).toEqual([
      [day.from - week, day.from],
      [day.from, day.to],
    ]);
  });

  test("returns separate grade changes for two measures of the same run and commits", async () => {
    using model = routeModel();
    const fixtures = [
      grade("before", day.from - hour, 8, 3),
      grade("first", day.from + hour, 11, 5),
      grade("last", day.from + 2 * hour, 10, 5),
      { ...grade("last", day.from + 2 * hour, 9, 6), run_attempt: 2 },
      { ...grade("safety-before", day.from - 2 * hour, 14, 9), measure: "safety" },
      { ...grade("first", day.from + hour, 11, 5), measure: "safety" },
      { ...grade("last", day.from + 2 * hour, 12, 2), measure: "safety" },
    ];
    const measured = (rows: typeof fixtures) =>
      standIn((params) => [coverage({ measure: "safety" }), ...listed(rows)(params)]);
    await publish(model.db, measured(fixtures.toReversed()));
    const result = await answer(model, launch, undefined, project);
    expect(result.status).toBe(200);
    expect(result.graded).toMatchObject({
      scoped: true,
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      measures: [
        {
          measure: "boot",
          before: { runId: runOf("before"), functions: 8, points: 3 },
          runs: [
            { commit: "first", repositoryId: "4001", branch: "topic" },
            {
              commit: "last",
              runId: runOf("last"),
              runAttempt: 1,
              functions: null,
              points: null,
              reason: "grading attempt 2 of this run replaced this result",
            },
            {
              commit: "last",
              runId: runOf("last"),
              runAttempt: 2,
              functions: 9,
              totals: { functions: 9000, points: 90 },
            },
          ],
          added: {
            from: "2026-12-25T23:00:00.000Z",
            through: "2026-12-26T02:00:00.000Z",
            functions: 1,
            points: 3,
            coversWindow: true,
          },
          reason: null,
        },
        {
          measure: "safety",
          before: { runId: runOf("safety-before"), functions: 14, points: 9 },
          runs: [{ commit: "first" }, { commit: "last" }],
          added: {
            from: "2026-12-25T22:00:00.000Z",
            through: "2026-12-26T02:00:00.000Z",
            functions: -2,
            points: -7,
            coversWindow: true,
          },
          reason: null,
        },
      ],
    });
    expect(result.source?.reason).toBeNull();
    await publish(model.db, measured(fixtures), "g2", observe + hour);
    const ordered = await answer(model, launch, undefined, project);
    expect(ordered.graded?.measures).toEqual(result.graded?.measures);

    const refusal = "The provider did not allow the second prior listing.";
    await publish(
      model.db,
      standIn((params) => {
        if (Number(params.until) > day.from)
          return [coverage({ measure: "safety" }), ...listed(fixtures)(params)];
        const boot = listed(fixtures.filter(({ measure }) => measure !== "safety"))(params);
        return [...boot, coverage({ measure: "safety", state: "refused", reason: refusal })];
      }),
      "g3",
      observe + 2 * hour
    );
    const partial = await answer(model, launch, undefined, project);
    expect(partial.graded?.measures).toMatchObject([
      {
        measure: "boot",
        before: { runId: runOf("before") },
        added: { functions: 1, points: 3, coversWindow: true },
        reason: null,
      },
      {
        measure: "safety",
        before: null,
        added: { functions: 1, points: -3, coversWindow: false },
        reason: expect.stringContaining(refusal),
      },
    ]);
  });

  const pushed = day.from + hour;
  const replaced = "grading attempt 2 of this run replaced this result";
  const retried = (row: Record<string, unknown>, fields: Record<string, unknown> = {}) => ({
    ...row,
    run_attempt: 2,
    graded_at: String(Number(row.pushed_at) + 3 * hour),
    loaded_at: String(Number(row.pushed_at) + 4 * hour),
    ...fields,
  });
  const unknownResult = (row: Record<string, unknown>, reason: string) => ({
    ...row,
    state: "unknown",
    reason,
    graded_at: null,
    grade_failed: null,
    checked: {},
    evidence: {},
  });
  const expired = "The saved result expired and no unchanged copy was kept.";
  const unusable = "The new grading job saved a result with no usable counts.";
  const unsaved = "result_missing";
  const failedJob = "grading_failed";
  const unproved = "The fixture's grading attempt could not be verified.";
  const twoResults =
    "the scoped grade read gives 2 different results for grading attempt 1 of this run";
  const noAttempt = "the scoped grade read does not say which grading attempt saved this result";
  const baseline = { commit: "before", functions: 8, points: 3 };
  interface AttemptCase {
    name: string;
    prior?: Record<string, unknown>[];
    rows: Record<string, unknown>[];
    before?: null;
    runs: Record<string, unknown>[];
    added: { functions: number | null; points: number | null; coversWindow: boolean } | null;
    reason?: string;
  }
  test.each<AttemptCase>([
    {
      name: "a failure then a success",
      rows: [
        { ...grade("pushed", pushed, 99, 9), grade_failed: 1 },
        retried(grade("pushed", pushed, 11, 5)),
      ],
      runs: [
        { runAttempt: 1, functions: null, points: null, reason: replaced },
        { runAttempt: 2, functions: 11, points: 5, reason: null },
      ],
      added: { functions: 3, points: 2, coversWindow: true },
    },
    {
      name: "a changed retry",
      rows: [grade("pushed", pushed, 10, 4), retried(grade("pushed", pushed, 9, 6))],
      runs: [
        { runAttempt: 1, functions: null, points: null, reason: replaced },
        { runAttempt: 2, functions: 9, points: 6, reason: null },
      ],
      added: { functions: 1, points: 3, coversWindow: true },
    },
    {
      name: "an unchanged retry",
      rows: [grade("pushed", pushed, 11, 5), retried(grade("pushed", pushed, 11, 5))],
      runs: [
        { runAttempt: 1, functions: null, points: null, reason: replaced },
        { runAttempt: 2, functions: 11, points: 5, reason: null },
      ],
      added: { functions: 3, points: 2, coversWindow: true },
    },
    {
      name: "a late old delivery",
      rows: [
        retried(grade("pushed", pushed, 9, 6)),
        { ...grade("pushed", pushed, 10, 4), loaded_at: String(pushed + 20 * hour) },
      ],
      runs: [
        { runAttempt: 1, functions: null, points: null, reason: replaced },
        { runAttempt: 2, functions: 9, points: 6, reason: null },
      ],
      added: { functions: 1, points: 3, coversWindow: true },
    },
    {
      name: "expiry with the copy",
      rows: [
        grade("first", pushed, 10, 4),
        grade("second", pushed + 2 * hour, 12, 7),
        { ...grade("second", pushed + 2 * hour, 12, 7), loaded_at: String(pushed + 30 * hour) },
      ],
      runs: [
        { commit: "first", functions: 10, points: 4, reason: null },
        {
          commit: "second",
          loadedAt: new Date(pushed + 4 * hour).toISOString(),
          functions: 12,
          points: 7,
          reason: null,
        },
      ],
      added: { functions: 4, points: 4, coversWindow: true },
    },
    {
      name: "expiry without the copy",
      rows: [
        grade("first", pushed, 10, 4),
        unknownResult(grade("second", pushed + 2 * hour, 12, 7), expired),
      ],
      runs: [
        { commit: "first", functions: 10, points: 4, reason: null },
        {
          commit: "second",
          functions: null,
          points: null,
          reason: expect.stringContaining(expired),
        },
      ],
      added: null,
      reason: expired,
    },
    {
      name: "the same commit on two branches",
      rows: [
        { ...grade("shared", pushed, 10, 4), run_id: runOf("run-topic") },
        {
          ...grade("shared", pushed + 2 * hour, 7, 2),
          branch: "other",
          run_id: runOf("run-other"),
        },
        retried(grade("shared", pushed + 2 * hour, 12, 5), {
          branch: "other",
          run_id: runOf("run-other"),
        }),
      ],
      runs: [
        { branch: "topic", runAttempt: 1, functions: 10, points: 4, reason: null },
        { branch: "other", runAttempt: 1, functions: null, points: null, reason: replaced },
        { branch: "other", runAttempt: 2, functions: 12, points: 5, reason: null },
      ],
      added: { functions: 4, points: 2, coversWindow: true },
    },
    {
      name: "a publication-only rerun, which saves attempt 1's result again",
      rows: [
        grade("pushed", pushed, 11, 5),
        { ...grade("pushed", pushed, 11, 5), loaded_at: String(pushed + 30 * hour) },
      ],
      runs: [
        {
          runAttempt: 1,
          loadedAt: new Date(pushed + 2 * hour).toISOString(),
          functions: 11,
          points: 5,
          reason: null,
        },
      ],
      added: { functions: 3, points: 2, coversWindow: true },
    },
    {
      name: "a new grading job whose result is unusable",
      rows: [
        grade("pushed", pushed, 11, 5),
        retried(unknownResult(grade("pushed", pushed, 13, 6), unusable)),
      ],
      runs: [
        { runAttempt: 1, functions: null, points: null, reason: replaced },
        {
          runAttempt: 2,
          functions: null,
          points: null,
          reason: expect.stringContaining(unusable),
        },
      ],
      added: null,
      reason: unusable,
    },
    ...[unsaved, failedJob].map((reason) => ({
      name: `the projection's unknown row for a new grading job: ${reason}`,
      rows: [
        grade("pushed", pushed, 11, 5),
        retried(unknownResult(grade("pushed", pushed, 0, 0), reason), {
          graded_at: null,
          totals: {},
        }),
      ],
      runs: [
        {
          runAttempt: 2,
          functions: null,
          points: null,
          reason: expect.stringMatching(new RegExp(`^${reason}\\.`)),
        },
        { runAttempt: 1, functions: null, points: null, reason: replaced },
      ],
      added: null,
      reason,
    })),
    {
      name: "two different results of one attempt",
      rows: [
        grade("pushed", pushed, 11, 5),
        { ...grade("pushed", pushed, 12, 5), loaded_at: String(pushed + 3 * hour) },
      ],
      runs: [
        { runAttempt: 1, functions: null, points: null, reason: twoResults },
        { runAttempt: 1, functions: null, points: null, reason: twoResults },
      ],
      added: { functions: null, points: null, coversWindow: true },
      reason: twoResults,
    },
    {
      name: "a result that names no grading attempt",
      rows: [{ ...grade("pushed", pushed, 11, 5), run_attempt: null }],
      runs: [{ runAttempt: null, functions: null, points: null, reason: noAttempt }],
      added: { functions: null, points: null, coversWindow: true },
      reason: noAttempt,
    },
    {
      name: "the projection's row whose grading attempt is unproved, beside an earlier attempt",
      rows: [
        grade("pushed", pushed, 11, 5),
        {
          ...unknownResult(grade("pushed", pushed, 0, 0), unproved),
          run_attempt: null,
          graded_at: String(pushed + 3 * hour),
        },
      ],
      runs: [
        { runAttempt: 1, functions: null, points: null, reason: noAttempt },
        {
          runAttempt: null,
          functions: null,
          points: null,
          reason: expect.stringMatching(/^The fixture's grading attempt could not be verified\./),
        },
      ],
      added: null,
      reason: unproved,
    },
    {
      name: "a baseline push whose new grading job saved no result",
      prior: [
        grade("before", day.from - hour, 8, 3),
        retried(unknownResult(grade("before", day.from - hour, 0, 0), unsaved)),
      ],
      rows: [grade("first", pushed, 11, 5), grade("last", pushed + 2 * hour, 13, 6)],
      before: null,
      runs: [
        { commit: "first", functions: 11, points: 5, reason: null },
        { commit: "last", functions: 13, points: 6, reason: null },
      ],
      added: { functions: 2, points: 1, coversWindow: false },
      reason: "The prior listing gives no usable graded run for this measure",
    },
  ])("reads each push's current grading attempt alone: $name", async (fixture) => {
    using model = routeModel();
    const prior = fixture.prior ?? [grade("before", day.from - hour, 8, 3)];
    await publish(model.db, standIn(listed([...prior, ...fixture.rows])));
    const { status, graded } = await answer(model, launch, undefined, project);
    expect(status).toBe(200);
    expect(graded?.measures).toHaveLength(1);
    const [measure] = graded?.measures ?? [];
    expect(measure?.before ?? null).toEqual(
      fixture.before === null ? null : expect.objectContaining(baseline)
    );
    expect(measure?.runs).toEqual(fixture.runs.map((run) => expect.objectContaining(run)));
    expect(measure?.added ?? null).toEqual(
      fixture.added === null ? null : expect.objectContaining(fixture.added)
    );
    if (fixture.reason === undefined) expect(measure?.reason).toBeNull();
    else expect(measure?.reason).toContain(fixture.reason);
    expect([graded?.functionsAdded, graded?.pointsAdded]).toEqual([
      fixture.added?.functions ?? null,
      fixture.added?.points ?? null,
    ]);
  });

  test("keeps the reason for a refused baseline when the window gives a partial change", async () => {
    using model = routeModel();
    const refusal = "The fixture denied access to the prior listing.";
    await publish(
      model.db,
      standIn((params) =>
        Number(params.until) <= day.from
          ? [coverage({ state: "refused", reason: refusal })]
          : listed([
              grade("first", day.from + hour, 11, 3),
              grade("last", day.from + 2 * hour, 9, 8),
            ])(params)
      )
    );
    const result = await answer(model, launch, undefined, project);
    expect(result.status).toBe(200);
    expect(result.graded).toMatchObject({
      repositories: [{ before: null, added: { functions: -2, points: 5, coversWindow: false } }],
      functionsAdded: -2,
      pointsAdded: 5,
      coversWindow: false,
      reason: expect.stringContaining(refusal),
      measures: [
        {
          measure: "boot",
          before: null,
          added: { functions: -2, points: 5, coversWindow: false },
          reason: expect.stringContaining(refusal),
        },
      ],
    });
    expect(result.source?.reason).toBeNull();
  });

  test("retains both the empty-window fact and the provider's baseline refusal", async () => {
    using model = routeModel();
    const refusal = "The prior grade listing is restricted to its provider.";
    await publish(
      model.db,
      standIn((params) =>
        Number(params.until) <= day.from
          ? [coverage({ state: "refused", reason: refusal })]
          : [coverage()]
      )
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.measures).toMatchObject([
      {
        measure: "boot",
        before: null,
        runs: [],
        added: null,
        reason: expect.stringContaining(refusal),
      },
    ]);
    expect(response.source?.reason).toBeNull();
  });

  test("distinguishes an empty covered baseline from an empty covered window", async () => {
    using model = routeModel();
    await publish(model.db, standIn(listed([grade("before", day.from - hour, 9, 2)])));
    const withBaseline = (await answer(model, launch, undefined, project)).graded?.measures?.[0];
    expect(withBaseline).toMatchObject({
      before: { commit: "before" },
      runs: [],
      added: null,
    });
    await publish(model.db, standIn(listed([])), "g2", observe + hour);
    const empty = (await answer(model, launch, undefined, project)).graded;
    const withoutBaseline = empty?.measures?.[0];
    expect(withoutBaseline).toMatchObject({
      before: null,
      runs: [],
      added: null,
    });
    expect(typeof withBaseline?.reason).toBe("string");
    expect(withoutBaseline?.reason).toContain(withBaseline?.reason ?? "");
    expect(withoutBaseline?.reason).not.toBe(withBaseline?.reason);
    expect(empty?.reason).toBe(withoutBaseline?.reason);
  });

  test("preserves a measure baseline when the window listing does not authorize its runs", async () => {
    using model = routeModel();
    const reason = "The current measure listing has not completed.";
    await publish(
      model.db,
      standIn((params) =>
        Number(params.until) <= day.from
          ? [coverage(), grade("before", day.from - hour, 9, 2)]
          : [coverage({ state: "partial", reason }), grade("inside", day.from + hour, 12, 3)]
      )
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.measures).toMatchObject([
      { measure: "boot", before: { commit: "before" }, runs: null, added: null, reason },
    ]);
  });

  test.each([
    { fixture: "no window push", pushAtEnd: false },
    { fixture: "only a push at the exclusive end", pushAtEnd: true },
  ])("keeps a measure with a covered baseline and $fixture", async ({ pushAtEnd }) => {
    using model = routeModel();
    const end = day.from + 2 * hour;
    const rows = listed([
      grade("primary-before", day.from - hour, 5, 3),
      grade("primary-inside", day.from + hour, 9, 4),
      grade("primary-at-end", end, 81, 17),
      { ...grade("second-before", day.from - hour, 26, 13), measure: "second" },
      ...(pushAtEnd ? [{ ...grade("second-at-end", end, 91, 42), measure: "second" }] : []),
    ]);
    await publish(
      model.db,
      standIn((params) => [
        ...rows(params),
        ...(Number(params.until) <= day.from ? [coverage({ measure: "second" })] : []),
      ])
    );
    const response = await answer(model, launch, undefined, project, {
      from: window.from,
      to: new Date(end).toISOString(),
    });
    expect(response.status).toBe(200);
    expect(response.graded?.measures).toMatchObject([
      {
        measure: "boot",
        runs: [{ commit: "primary-inside" }],
        added: { functions: 4, points: 1, coversWindow: true },
        reason: null,
      },
      {
        measure: "second",
        coverage: [],
        before: { commit: "second-before", functions: 26, points: 13 },
        runs: null,
        added: null,
      },
    ]);
    expect(response.graded?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual([
      "primary-inside",
    ]);
    expect(response.graded?.measures?.[1]?.reason?.trim()).toBeTruthy();
  });

  test("keeps the known run's measures when the window listing has no rows", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn((params) =>
        Number(params.until) <= day.from
          ? [
              coverage(),
              grade("primary-before", day.from - hour, 5, 3),
              coverage({ measure: "second" }),
              { ...grade("second-before", day.from - hour, 26, 13), measure: "second" },
            ]
          : []
      )
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.status).toBe(200);
    expect(response.graded?.measures).toMatchObject([
      {
        measure: "boot",
        before: { commit: "primary-before", functions: 5, points: 3 },
        coverage: [],
        runs: null,
        added: null,
      },
      {
        measure: "second",
        before: { commit: "second-before", functions: 26, points: 13 },
        coverage: [],
        runs: null,
        added: null,
      },
    ]);
    for (const measure of response.graded?.measures ?? []) {
      expect(measure.reason?.trim()).toBeTruthy();
    }
  });

  test.each([
    {
      name: "both pushes",
      from: "2026-12-26T01:00:00Z",
      to: "2026-12-26T03:00:00.001Z",
      measure: null,
    },
    {
      name: "neither push",
      from: "2026-12-26T01:59:59.999Z",
      to: "2026-12-26T02:00:00.001Z",
      measure: null,
    },
    {
      name: "only the earlier push",
      from: "2026-12-26T01:00:00Z",
      to: "2026-12-26T02:00:00.001Z",
      measure: null,
    },
    {
      name: "only the later push",
      from: "2026-12-26T01:59:59.999Z",
      to: "2026-12-26T03:00:00.001Z",
      measure: null,
    },
    {
      name: "one nanosecond into the earlier piece",
      from: "2026-12-26T01:59:59.999999999Z",
      to: "2026-12-26T02:00:00.001Z",
      measure: null,
    },
    {
      name: "one nanosecond into the later piece",
      from: "2026-12-26T01:00:00Z",
      to: "2026-12-26T02:00:00.000000001Z",
      measure: null,
    },
    {
      name: "the start touches the earlier piece",
      from: "2026-12-26T02:00:00Z",
      to: "2026-12-26T03:00:00.001Z",
      measure: "later-measure",
    },
    {
      name: "the end touches the later piece",
      from: "2026-12-26T01:00:00Z",
      to: "2026-12-26T02:00:00Z",
      measure: "earlier-measure",
    },
  ])(
    "reads the run of the experiment's saved mapping with $name",
    async ({ from, to, measure }) => {
      using model = routeModel();
      const split = at("2026-12-26T02:00:00Z");
      await publish(
        model.db,
        standIn((params) =>
          Number(params.until) <= split
            ? [{ ...grade("earlier-push", split - hour, 5, 3), measure: "earlier-measure" }]
            : [
                {
                  ...grade("later-push", split + hour, 9, 4),
                  measure: "later-measure",
                  run_key: "new-run",
                },
              ]
        ),
        "g",
        observe,
        2_000,
        { ...cut, from: split }
      );
      const wide = await answer(model, launch, undefined, project);
      const reply = await answer(model, launch, undefined, project, { from, to });
      expect(wide.status).toBe(200);
      expect(wide.graded?.measures).toBeUndefined();
      const conflict = wide.graded?.reason;
      expect(conflict).toContain("the experiment's saved mapping names more than one run");
      expect(reply.status).toBe(200);
      expect(reply.graded).toMatchObject({
        repositories: [],
        functionsAdded: null,
        pointsAdded: null,
        coversWindow: false,
      });
      expect(reply.source).toMatchObject({ publishedAt: null, version: null });
      if (measure === null) {
        expect(reply.graded?.measures).toBeUndefined();
        expect(reply.graded?.reason).toBe(conflict);
        expect(reply.source?.reason).toBe(conflict);
      } else {
        expect(reply.graded?.measures).toMatchObject([
          { measure, coverage: [], before: null, runs: null, added: null },
        ]);
        expect(reply.source?.reason?.trim()).toBeTruthy();
        expect(reply.source?.reason).not.toBe(conflict);
      }
    }
  );

  test("withholds an ambiguous prior baseline at a fractional cutoff and keeps the current runs", async () => {
    const split = at("2026-12-26T02:00:00Z");
    const cutoff = at("2027-01-02T02:00:00Z");
    const end = at("2027-01-03T02:00:00Z");
    using model = routeModel(end);
    await publish(
      model.db,
      standIn((params) => {
        if (Number(params.until) <= split)
          return [{ ...grade("old-push", split - hour, 701, 211), run_key: "old-run" }];
        if (Number(params.until) <= cutoff)
          return [
            coverage({ covered_from: split, covered_until: cutoff, listed_at: cutoff }),
            grade("baseline", cutoff - hour, 80, 30),
          ];
        return [
          coverage({ covered_from: cutoff, covered_until: end, listed_at: end }),
          grade("first", cutoff + hour, 53, 31),
          grade("last", cutoff + 2 * hour, 41, 29),
        ];
      }),
      "g",
      end + hour,
      2_000,
      { ...cut, from: split, to: end }
    );
    const fractional = await answer(model, launch, undefined, project, {
      from: "2027-01-02T01:59:59.999999999Z",
      to: "2027-01-03T02:00:00Z",
    });
    const touching = await answer(model, launch, undefined, project, {
      from: "2027-01-02T02:00:00Z",
      to: "2027-01-03T02:00:00Z",
    });
    expect([fractional.status, touching.status]).toEqual([200, 200]);
    expect(fractional.graded?.measures).toMatchObject([
      {
        measure: "boot",
        before: null,
        runs: [
          { commit: "first", functions: 53, points: 31 },
          { commit: "last", functions: 41, points: 29 },
        ],
        added: { functions: -12, points: -2, coversWindow: false },
      },
    ]);
    expect(fractional.graded?.measures?.[0]?.reason?.trim()).toBeTruthy();
    expect(fractional.source?.reason).toBeNull();
    expect(touching.graded?.measures).toMatchObject([
      {
        measure: "boot",
        before: { commit: "baseline", functions: 80, points: 30 },
        runs: [
          { commit: "first", functions: 53, points: 31 },
          { commit: "last", functions: 41, points: 29 },
        ],
        added: { functions: -39, points: -1, coversWindow: true },
        reason: null,
      },
    ]);
    expect(touching.source?.reason).toBeNull();
  });

  test.each([
    { name: "two prior runs", bindTail: true, expectedMeasures: undefined },
    {
      name: "one prior run with no eligible push",
      bindTail: false,
      expectedMeasures: [{ measure: "boot", coverage: [], before: null, runs: null, added: null }],
    },
  ])(
    "uses the saved prior bindings after a stopped refresh with $name",
    async ({ bindTail, expectedMeasures }) => {
      using model = routeModel();
      const split = at("2026-12-26T02:00:00Z");
      const cutoff = at("2026-12-26T04:00:00Z");
      await publish(
        model.db,
        standIn((params) =>
          Number(params.until) <= split
            ? [grade("old-push", split - week + hour, 5, 3)]
            : bindTail
              ? [{ ...grade("new-push", split + hour, 9, 4), run_key: "new-run" }]
              : []
        ),
        "g",
        observe,
        2_000,
        { ...cut, from: split, to: cutoff }
      );
      const reply = await answer(model, launch, undefined, project, {
        from: "2026-12-26T04:00:00Z",
        to: "2026-12-27T00:00:00Z",
      });
      expect(reply.status).toBe(200);
      expect(reply.graded).toMatchObject({
        repositories: [],
        functionsAdded: null,
        pointsAdded: null,
        coversWindow: false,
      });
      if (expectedMeasures === undefined) {
        expect(reply.graded?.measures).toBeUndefined();
        expect(reply.graded?.reason).toBe(reply.source?.reason);
      } else {
        expect(reply.graded?.measures).toMatchObject(expectedMeasures);
      }
      expect(reply.source?.reason?.trim()).toBeTruthy();
      expect(reply.source?.observedAt).toBeNull();
    }
  );

  test("keeps the repeated key and its roster within the selected project and experiment", async () => {
    using model = routeModel();
    const split = at("2026-12-26T02:00:00Z");
    await publish(
      model.db,
      standIn(
        listed([
          grade("first-in-window", day.from + 30 * 60_000, 7, 2),
          grade("across-split", split - hour, 9, 4),
        ])
      ),
      "g",
      observe,
      2_000,
      { ...cut, from: split }
    );
    for (const [otherProject, otherExperiment] of [
      ["OTHER", launch],
      [project, "linux-exp-other"],
    ] as const) {
      const unrelated = coverage({
        project: otherProject,
        experiment_id: otherExperiment,
        measure: "unrelated-measure",
        run_key: "unrelated-run",
      });
      model.db.run("INSERT INTO experiment_scoped_grade_pieces VALUES (?, ?, ?, ?, ?)", [
        otherProject,
        otherExperiment,
        split,
        day.to,
        JSON.stringify([unrelated]),
      ]);
    }
    const reply = await answer(model, launch, undefined, project, {
      from: window.from,
      to: "2026-12-26T02:00:00.001Z",
    });
    expect(reply.status).toBe(200);
    expect(reply.graded?.measures).toMatchObject([
      {
        measure: "boot",
        before: null,
        runs: [
          { commit: "first-in-window", functions: 7, points: 2 },
          { commit: "across-split", functions: 9, points: 4 },
        ],
        added: { functions: 2, points: 2, coversWindow: false },
      },
    ]);
    expect(reply.graded?.measures?.[0]?.reason?.trim()).toBeTruthy();
    expect(reply.source?.reason).toBeNull();
  });

  test("keeps separate prior and current listing refusals in the single-measure answer", async () => {
    using model = routeModel();
    const priorReason = "The prior fixture listing was refused.";
    const currentReason = "The current fixture listing was refused.";
    await publish(
      model.db,
      standIn((params) => [
        coverage({
          state: "refused",
          reason: Number(params.until) <= day.from ? priorReason : currentReason,
        }),
      ])
    );
    const { graded } = await answer(model, launch, undefined, project);
    expect(graded?.reason).toContain(priorReason);
    expect(graded?.reason).toContain(currentReason);
    expect(graded?.reason).toBe(graded?.measures?.[0]?.reason);
  });

  test("takes a partial change only from the current run when the baseline belongs to another", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn((params) =>
        Number(params.until) <= day.from
          ? [
              coverage({ run_key: "different-run" }),
              { ...grade("foreign", day.from - hour, 19, 14), run_key: "different-run" },
              coverage({ run_key: "different-run", measure: "retired" }),
            ]
          : listed([
              grade("first", day.from + hour, 7, 5),
              grade("last", day.from + 2 * hour, 9, 4),
            ])(params)
      )
    );
    const response = await answer(model, launch, undefined, project);
    const fractional = await answer(model, launch, undefined, project, {
      ...window,
      from: "2026-12-26T00:00:00.000000001Z",
    });
    expect([response.status, fractional.status]).toEqual([200, 200]);
    // toMatchObject below writes its asymmetric matchers into the received objects.
    const [whole, trimmed] = [response, fractional].map(
      ({ graded }) => graded?.measures?.[0]?.reason
    );
    expect(whole).toContain("the prior listing belongs to another run of the experiment");
    expect(trimmed).toEqual(expect.any(String));
    expect(trimmed).not.toBe(whole);
    for (const current of [response, fractional]) {
      expect(current.graded?.measures).toMatchObject([
        {
          measure: "boot",
          before: null,
          runs: [
            { commit: "first", functions: 7, points: 5 },
            { commit: "last", functions: 9, points: 4 },
          ],
          added: { functions: 2, points: -1, coversWindow: false },
          reason: expect.any(String),
        },
      ]);
      expect(current.source?.reason).toBeNull();
    }
  });

  test.each([
    {
      providerReason: "The fixture lost the build result.",
      evidence: { build: "missing", collector: "ok" },
      change: { functions: null, points: 3 },
    },
    {
      providerReason: "The fixture lost the collector result.",
      evidence: { build: "ok", collector: "missing" },
      change: { functions: 2, points: null },
    },
    {
      providerReason: "The fixture lost both the build and the collector results.",
      evidence: { build: "missing", collector: "missing" },
      change: { functions: null, points: null },
    },
  ])(
    "keeps each available change when the endpoint has incomplete evidence: $providerReason",
    async ({ providerReason, evidence, change }) => {
      using model = routeModel();
      await publish(
        model.db,
        standIn(
          listed([
            grade("before", day.from - hour, 7, 4),
            {
              ...grade("inside", day.from + hour, 9, 7),
              commit: null,
              repository_id: null,
              repo: null,
              evidence,
              reason: providerReason,
            },
          ])
        )
      );
      const response = await answer(model, launch, undefined, project);
      expect(response.graded?.measures).toMatchObject([
        {
          measure: "boot",
          before: { runId: runOf("before") },
          runs: [{ runId: runOf("inside"), commit: null, repositoryId: null, repo: null }],
          added: { ...change, coversWindow: true },
        },
      ]);
      expect(response.graded?.measures?.[0]?.reason?.split(providerReason)).toHaveLength(2);
    }
  );

  test("keeps a shared provider explanation once across missing counts at different endpoints", async () => {
    using model = routeModel();
    const providerReason = "The fixture omitted some endpoint evidence.";
    await publish(
      model.db,
      standIn(
        listed([
          {
            ...grade("before", day.from - hour, 7, 4),
            evidence: { build: "missing", collector: "ok" },
            reason: providerReason,
          },
          {
            ...grade("inside", day.from + hour, 9, 7),
            evidence: { build: "ok", collector: "missing" },
            reason: providerReason,
          },
        ])
      )
    );
    const { graded } = await answer(model, launch, undefined, project);
    const measure = graded?.measures?.[0];
    expect(measure?.added).toMatchObject({ functions: null, points: null, coversWindow: true });
    expect(measure?.reason?.split(providerReason)).toHaveLength(2);
  });

  test("requires coverage only from the first stored point up to the exclusive point", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn((params) =>
        Number(params.since) < day.from
          ? [coverage({ covered_until: day.from })]
          : [
              coverage({ covered_from: day.from + 1000, covered_until: day.from + 1002 }),
              grade("first-covered-point", day.from + 1000, 9, 1),
              grade("primary-before-first-point", day.from + 999, 87, 22),
              { ...grade("out-of-window", day.from + 999, 20, 3), measure: "second" },
              coverage({
                measure: "empty-outside-window",
                covered_from: day.from + 500,
                covered_until: day.from + 500,
              }),
            ]
      )
    );
    const response = await answer(model, launch, undefined, project, {
      from: "2026-12-26T00:00:00.999999999Z",
      to: "2026-12-26T00:00:01.001000001Z",
    });
    expect(response.graded?.measures).toMatchObject([
      {
        measure: "boot",
        coverage: [
          {
            coveredFrom: "2026-12-26T00:00:01.000Z",
            coveredUntil: "2026-12-26T00:00:01.002Z",
          },
        ],
        runs: [{ commit: "first-covered-point" }],
      },
      { measure: "empty-outside-window", coverage: [], runs: null, added: null },
      { measure: "second", coverage: [], runs: null, added: null },
    ]);
    expect(response.graded?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual([
      "first-covered-point",
    ]);
    expect(response.graded?.measures?.[1]?.reason?.trim()).toBeTruthy();
    expect(response.graded?.measures?.[2]?.reason?.trim()).toBeTruthy();
  });

  test("reports an in-window grade under its own measure even without coverage", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(
        listed([
          grade("covered", day.from + hour, 9, 2),
          { ...grade("uncovered", day.from + hour, 17, 6), measure: "second" },
        ])
      )
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.measures).toMatchObject([
      { measure: "boot", runs: [{ commit: "covered" }] },
      { measure: "second", coverage: [], runs: null, added: null, reason: expect.any(String) },
    ]);
  });

  test("a covered sub-millisecond window at the end of a source piece has no pushes", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn((params) => [
        ...listed([grade("outside", day.to - 1, 9, 1)])(params),
        ...(Number(params.until) === day.to
          ? [coverage({ measure: "outside", covered_from: day.to - 1, covered_until: day.to - 1 })]
          : []),
      ])
    );
    const response = await answer(model, launch, undefined, project, {
      from: "2026-12-26T23:59:59.999000001Z",
      to: "2026-12-27T00:00:00.000Z",
    });
    expect(response.graded).toMatchObject({
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: expect.stringMatching(/\S/),
      measures: [
        { measure: "boot", before: { commit: "outside" }, runs: [], added: null },
        { measure: "outside", coverage: [], before: null, runs: null, added: null },
      ],
    });
    expect(response.source?.observedAt).toBe(new Date(observe).toISOString());
    expect(response.graded?.measures?.[1]?.reason?.trim()).toBeTruthy();
  });

  test("exposes only the checked counts supported by each grade's evidence and state", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(
        listed([
          {
            ...grade("build-only", day.from, 7, 1),
            evidence: { build: "ok", collector: "missing" },
          },
          {
            ...grade("points-only", day.from + 1, 9, 5),
            evidence: { build: "partial", collector: "ok" },
          },
          { ...grade("failed", day.from + 2, 99, 8), grade_failed: 1 },
          {
            ...grade("conflict", day.from + 3, 99, 9),
            state: "conflicted",
            graded_at: null,
            reason: "two results disagree",
          },
        ])
      )
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.repositories[0]?.grades).toMatchObject([
      { commit: "build-only", functions: 7, proofs: 17, links: 27, points: null },
      { commit: "points-only", functions: null, proofs: null, links: null, points: 5 },
      { commit: "failed", functions: null, proofs: null, links: null, points: null },
      {
        commit: "conflict",
        functions: null,
        proofs: null,
        links: null,
        points: null,
        reason: expect.stringContaining("two results disagree"),
      },
    ]);
    expect(response.graded?.functionsAdded).toBeNull();
    expect(response.graded?.pointsAdded).toBeNull();
  });

  test("reports a covered empty listing and keeps it after a refused refresh", async () => {
    using model = routeModel();
    await publish(model.db, standIn(listed([])));
    const covered = await answer(model, launch, undefined, project);
    expect(covered.graded).toMatchObject({
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: expect.stringMatching(/\S/),
    });
    expect(covered.source).toMatchObject({
      observedAt: new Date(observe).toISOString(),
      publishedAt: window.to,
      reason: null,
    });

    await publish(
      model.db,
      standIn(() => {
        throw new StoreResponseError(403, undefined, "private exception payload");
      }),
      "g2",
      observe + hour
    );
    const kept = await answer(model, launch, undefined, project);
    expect(kept.graded?.repositories).toEqual([]);
    expect(kept.source?.failure).toEqual({ kind: "refused", httpStatus: 403 });
    expect(JSON.stringify(kept)).not.toContain("private exception payload");
    expect(kept.source?.observedAt).toBe(covered.source?.observedAt as string);

    const otherProject = await answer(model, launch, undefined, "OTHER");
    expect(otherProject.source?.observedAt).toBeNull();
    expect(otherProject.source?.failure).toBeUndefined();
  });

  test("a repository with a baseline and no window run leaves the aggregate change unknown", async () => {
    using model = routeModel();
    const secondRepo = "example/other-repository";
    // Runs pushed and graded at the same times are ordered by their workflow run IDs.
    const secondBaseline = {
      ...grade("other-before", day.from - hour, 17, 2),
      repository_id: "4002",
      repo: secondRepo,
      run_id: "2",
    };
    const baseline = { ...grade("before", day.from - hour, 10, 1), run_id: "1" };
    const current = { ...grade("in-window", day.from + hour, 13, 4), run_id: "3" };
    await publish(model.db, standIn(listed([baseline, secondBaseline, current])));
    const answerWithMissingEndpoint = await answer(model, launch, undefined, project);
    expect(answerWithMissingEndpoint.graded).toMatchObject({
      repositories: [
        { repo, added: { functions: 3, points: 3, coversWindow: true } },
        {
          repo: secondRepo,
          before: { commit: "other-before" },
          grades: [],
          added: null,
        },
      ],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: expect.stringMatching(/\S/),
    });
    expect(answerWithMissingEndpoint.source?.reason).toBeNull();

    const secondCurrent = {
      ...grade("other-in-window", day.from + hour, 21, 3),
      repository_id: "4002",
      repo: secondRepo,
      run_id: "4",
    };
    await publish(
      model.db,
      standIn(listed([baseline, secondBaseline, current, secondCurrent])),
      "g2",
      observe + hour
    );
    const complete = await answer(model, launch, undefined, project);
    expect(complete.graded).toMatchObject({
      functionsAdded: 7,
      pointsAdded: 4,
      coversWindow: true,
      measures: [
        {
          measure: "boot",
          before: { commit: "other-before" },
          added: { functions: 4, points: 1, coversWindow: true },
        },
      ],
      reason: null,
    });
  });

  test("reports an empty answer of the scoped function as unknown", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(() => [])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.repositories).toEqual([]);
    expect(response.graded?.functionsAdded).toBeNull();
    expect(response.graded?.pointsAdded).toBeNull();
    expect(response.source?.failure).toBeUndefined();
    expect(response.graded?.reason).toBeTruthy();
  });

  test("keeps a measure with short coverage unknown while another measure remains readable", async () => {
    using model = routeModel();
    const short = "The fixture has not finished listing this measure.";
    const otherRuns = [
      { ...grade("before", day.from - hour, 7, 1), measure: "another-measure" },
      { ...grade("during", day.from + hour, 9, 4), measure: "another-measure" },
    ];
    await publish(
      model.db,
      standIn((params) => [
        coverage({ measure: "another-measure" }),
        ...listed(otherRuns)(params).filter(({ kind }) => kind === "grade"),
        coverage({ covered_until: day.to - hour, reason: short }),
      ])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.measures).toMatchObject([
      { measure: "another-measure", added: { functions: 2, points: 3 }, reason: null },
      {
        measure: "boot",
        runs: null,
        added: null,
        reason: short,
      },
    ]);
  });

  test("a zero-length listing keeps its provider's coverage reason", async () => {
    using model = routeModel();
    const reason = "The fixture's signed listing has not finished.";
    await publish(
      model.db,
      standIn(() => [coverage({ covered_from: day.from, covered_until: day.from, reason })])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.source?.reason).toBe(reason);
    expect(response.graded?.reason).toBe(response.graded?.measures?.[0]?.reason);
    expect(response.graded?.reason?.split(reason)).toHaveLength(2);
  });

  test("current pieces assigned to different runs cannot replace the prior scoped grades", async () => {
    using model = routeModel();
    await publish(model.db, standIn(listed([grade("kept", day.from, 7, 1)])));
    await publish(
      model.db,
      standIn((params) => [
        coverage({
          covered_from: params.since,
          covered_until: params.until,
          ...(Number(params.since) >= day.from + week ? { run_key: "another-run" } : {}),
        }),
      ]),
      "g2",
      observe + hour,
      2_000,
      { ...cut, to: day.from + week + hour }
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.repositories[0]?.grades.map(({ commit }) => commit)).toEqual(["kept"]);
    expect(response.source?.observedAt).toBe(new Date(observe).toISOString());
  });

  test("a grade with no repository identity keeps its provider reason", async () => {
    using model = routeModel();
    const reason = "The commit has no verified repository binding.";
    await publish(
      model.db,
      standIn(
        listed([
          {
            ...grade("unassigned", day.from, 30, 5),
            repository_id: null,
            repo: null,
            state: "refused",
            reason,
          },
        ])
      )
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded).toMatchObject({
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      reason: expect.stringContaining(reason),
    });
  });

  test("a malformed answer preserves the earlier grade and its observation time", async () => {
    using model = routeModel();
    await publish(model.db, standIn(listed([grade("kept", day.from, 31, 2)])));
    await publish(
      model.db,
      standIn(
        listed([
          grade("new", day.from, 99, 9),
          { ...grade("foreign", day.from + 1, 97, 9), project: "OTHER" },
        ])
      ),
      "g2",
      observe + hour
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.repositories[0]?.grades.map(({ commit }) => commit)).toEqual(["kept"]);
    expect(response.source?.failure).toEqual({ kind: "corrupt_answer" });
    expect(response.source?.observedAt).toBe(new Date(observe).toISOString());
  });

  test.each([
    { name: "a workflow run ID that is not a number", fields: { run_id: "run-1" } },
    { name: "workflow run 0", fields: { run_id: "0" } },
    { name: "repository 0", fields: { repository_id: 0 } },
    {
      name: "a repository ID past the safe integers",
      fields: { repository_id: "9007199254740993" },
    },
    { name: "grading attempt 0", fields: { run_attempt: 0 } },
    { name: "an empty repository name", fields: { repo: "" } },
    { name: "an empty commit", fields: { commit: "" } },
    { name: "an empty state", fields: { state: "" } },
  ])(
    "refuses a grade row with $name as a malformed answer, and keeps the earlier read",
    async ({ fields }) => {
      using model = routeModel();
      await publish(model.db, standIn(listed([grade("kept", day.from, 31, 2)])));
      await publish(
        model.db,
        standIn(listed([{ ...grade("new", day.from + hour, 99, 9), ...fields }])),
        "g2",
        observe + hour
      );
      const response = await answer(model, launch, undefined, project);
      expect(response.source?.failure).toEqual({ kind: "corrupt_answer" });
      expect(response.graded?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual(["kept"]);
    }
  );

  test("reads a grade row whose every nullable field is null, and refuses none of them", async () => {
    using model = routeModel();
    const unverified = {
      ...grade("unverified", day.from + hour, 0, 0),
      state: null,
      reason: null,
      repository_id: null,
      repo: null,
      branch: null,
      commit: null,
      release_slug: null,
      release_commit: null,
      run_id: null,
      run_attempt: null,
      graded_at: null,
      loaded_at: null,
      decision_url: null,
      grade_failed: null,
      checked: { "built.functions": null, "built.proofs": null, "built.links": null, points: null },
      totals: { functions: null, proofs: null, links: null, points: null },
      evidence: { build: null, collector: null },
    };
    await publish(model.db, standIn(listed([unverified])));
    const response = await answer(model, launch, undefined, project);
    expect(response.source?.failure).toBeUndefined();
    expect(response.graded?.measures?.[0]?.runs).toEqual([
      {
        commit: null,
        pushedAt: new Date(day.from + hour).toISOString(),
        gradedAt: null,
        functions: null,
        proofs: null,
        links: null,
        points: null,
        reason: "the scoped grade read does not say which grading attempt saved this result",
        repositoryId: null,
        repo: null,
        branch: null,
        releaseSlug: null,
        releaseCommit: null,
        runId: null,
        runAttempt: null,
        loadedAt: null,
        state: null,
        decisionUrl: null,
        totals: { functions: null, proofs: null, links: null, points: null },
      },
    ]);
  });

  const privateText = "private fixture payload";
  const httpFailures: {
    name: string;
    status: number;
    code?: number;
    kind: GradeFailure["kind"];
  }[] = [
    { name: "provider code 46", status: 500, code: 46, kind: "missing_function" },
    { name: "provider code 60", status: 500, code: 60, kind: "missing_function" },
    { name: "HTTP 403", status: 403, kind: "refused" },
    { name: "provider code 497", status: 403, code: 497, kind: "refused" },
    { name: "provider code 159", status: 500, code: 159, kind: "timeout" },
    { name: "provider code 209", status: 200, code: 209, kind: "timeout" },
    { name: "HTTP 408", status: 408, kind: "timeout" },
    { name: "HTTP 504", status: 504, kind: "timeout" },
  ];

  async function viaHttp(db: Database, reply: () => Response) {
    using http = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: reply });
    await publish(db, createReader({ TRANSCRIPT_STORE_URL: http.url.href }));
  }

  async function assertUnreadFailure(model: Model, failure: GradeFailure) {
    const response = await answer(model, launch, undefined, project);
    expect(response.status).toBe(200);
    expect(response.source?.observedAt).toBeNull();
    expect(response.source?.failure).toEqual(failure);
    expect(response.graded).toMatchObject({
      functionsAdded: null,
      pointsAdded: null,
      reason: response.source?.reason,
    });
    expect(response.source?.reason).toBeTruthy();
    expect(JSON.stringify(response)).not.toContain(privateText);
    const saved = surfacePreparation(model.db, gradesSurfaceOf(project));
    expect(saved?.failedAt).toBe(observe);
    expect(saved?.reason).not.toContain(privateText);
  }

  test.each(httpFailures)(
    "propagates a typed scoped failure for $name",
    async ({ status, code, kind }) => {
      using model = routeModel();
      await viaHttp(
        model.db,
        () =>
          new Response(privateText, {
            status,
            headers: code === undefined ? {} : { "X-ClickHouse-Exception-Code": String(code) },
          })
      );
      await assertUnreadFailure(model, {
        kind,
        httpStatus: status,
        ...(code === undefined ? {} : { clickHouseCode: code }),
      });
    }
  );

  test.each([
    { name: "invalid JSON", body: privateText, count: 1 },
    { name: "invalid UTF-8", body: new Uint8Array([255]), count: 1 },
    { name: "short answer", body: "", count: 1 },
    { name: "successful status with no body", body: null, count: 1, status: 204 },
  ])("propagates a typed scoped failure for $name", async ({ body, count, status }) => {
    using model = routeModel();
    await viaHttp(
      model.db,
      () =>
        new Response(body, {
          status,
          headers: { "X-ClickHouse-Summary": JSON.stringify({ result_rows: count }) },
        })
    );
    await assertUnreadFailure(model, { kind: "corrupt_answer" });
  });

  test("propagates a typed scoped failure when the preparation budget expires", async () => {
    using model = routeModel();
    const stalls: StoreReader = async function* (_sql, _params, _decode, signal) {
      signal.throwIfAborted();
      const { promise, resolve } = Promise.withResolvers<void>();
      signal.addEventListener("abort", () => resolve(), { once: true });
      await promise;
      signal.throwIfAborted();
    };
    await publish(model.db, stalls, "g", observe, 5);
    await assertUnreadFailure(model, { kind: "timeout" });
  });

  test("a legacy grade failure reason remains readable without a typed failure", async () => {
    using model = routeModel();
    const reason = "its refresh failed: the store refused the read (HTTP 403)";
    prepared(model.db, gradesSurfaceOf(project), null, reason);
    const response = await answer(model, launch, undefined, project);
    expect(response.source).toMatchObject({ observedAt: null, reason });
    expect(response.source?.failure).toBeUndefined();
  });

  test("a corrupt saved grade failure does not expose its payload as an explanation", async () => {
    using model = routeModel();
    prepared(
      model.db,
      gradesSurfaceOf(project),
      null,
      `grade-failure/v1:${JSON.stringify({ failure: { kind: "unknown" }, reason: privateText })}`
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.status).toBe(200);
    expect(response.source?.failure).toBeUndefined();
    expect(response.source?.reason).toBeTruthy();
    expect(JSON.stringify(response)).not.toContain(privateText);
  });

  test("grades age from the newest applicable listing through rereads and a failed observation", async () => {
    using model = routeModel();
    prepared(model.db, experimentSurface, "g");
    model.db.run("UPDATE surface_preparations SET observed_at = ? WHERE surface = ?", [
      day.to - hour,
      experimentSurface,
    ]);
    const publication = "2026-12-26T22:00:00.000Z";
    const sameListing = standIn((params) =>
      Number(params.since) < day.from
        ? [
            coverage({ listed_at: observe - hour, covered_until: day.from }),
            grade("before", day.from - hour, 7, 2),
          ]
        : [
            coverage({ listed_at: day.to - 4 * hour }),
            coverage({ listed_at: at(publication) }),
            grade("at-start", day.from, 20, 5),
          ]
    );
    await publish(model.db, sameListing);
    const first = await answer(model, launch, undefined, project);
    await publish(model.db, sameListing, "g2", observe + hour);
    const reread = await answer(model, launch, undefined, project);
    await publish(
      model.db,
      standIn(() => {
        throw new StoreResponseError(403, undefined, privateText);
      }),
      "g3",
      observe + 2 * hour
    );
    const held = await answer(model, launch, undefined, project);
    expect([first.status, reread.status, held.status]).toEqual([200, 200, 200]);
    expect([first, reread, held].map(({ source }) => source?.observedAt)).toEqual([
      "2026-12-27T02:00:00.000Z",
      "2026-12-27T03:00:00.000Z",
      "2026-12-27T03:00:00.000Z",
    ]);
    if (!first.sources) throw new Error("Expected a native Experiment receipt.");
    for (const response of [first, reread, held]) {
      expect(response.source).toMatchObject({ publishedAt: publication, version: publication });
      expect(response.graded).toMatchObject({
        functionsAdded: 13,
        pointsAdded: 3,
        coversWindow: true,
      });
      const { sources } = response;
      if (!sources) throw new Error("Expected a native Experiment receipt.");
      const now = at("2026-12-27T04:30:00.000Z");
      // The page ages grades from the listing that published them and a source that sends no
      // publication time from the server's read.
      const ageMinutes = (time: string | null | undefined) =>
        time == null ? null : (now - at(time)) / 60_000;
      expect({
        grades: ageMinutes(sources.grades.publishedAt),
        sessions: ageMinutes(sources.sessions.observedAt),
        calls: ageMinutes(sources.calls.observedAt),
      }).toEqual({ grades: 390, sessions: 270, calls: 330 });
      expect(sources.merges).toEqual(first.sources.merges);
    }
    expect(held.source?.failure).toEqual({ kind: "refused", httpStatus: 403 });
    const saved = surfacePreparation(model.db, gradesSurfaceOf(project));
    expect(saved).toMatchObject({
      generation: "g2",
      observedAt: observe + hour,
      failedAt: observe + 2 * hour,
    });
    await publish(model.db, sameListing, "g4", observe + 3 * hour);
    const recovered = await answer(model, launch, undefined, project);
    expect(recovered.source).toEqual({
      observedAt: "2026-12-27T05:00:00.000Z",
      publishedAt: publication,
      version: publication,
      reason: null,
      refreshReason: null,
    });
    expect(surfacePreparation(model.db, gradesSurfaceOf(project))?.failedAt).toBeNull();
  });

  test("a kept grade listing without a listing timestamp has unknown publication age", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(() => [coverage({ listed_at: null })])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded).toMatchObject({
      functionsAdded: null,
      pointsAdded: null,
      reason: expect.stringMatching(/\S/),
    });
    expect(response.source).toMatchObject({
      observedAt: "2026-12-27T02:00:00.000Z",
      publishedAt: null,
      version: null,
    });
    expect(response.source?.reason).toBeTruthy();
  });

  test("a short grade listing has its own publication age even when changes are unknown", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(() => [
        coverage({ covered_until: day.to - hour, listed_at: day.to - 2 * hour }),
        coverage({ covered_from: day.to, covered_until: day.to + hour, listed_at: day.to }),
      ])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.status).toBe(200);
    expect(response.graded).toMatchObject({ functionsAdded: null, pointsAdded: null });
    expect(response.source).toMatchObject({
      observedAt: "2026-12-27T02:00:00.000Z",
      publishedAt: "2026-12-26T22:00:00.000Z",
      version: "2026-12-26T22:00:00.000Z",
    });
  });
});

describe("a read model that applied an earlier experiment.004", () => {
  const kept = (db: Database) =>
    db
      .query<{ registered: number | null; functions: number | null; points: number | null }, []>(
        "SELECT registered, functions, points FROM experiment_grades ORDER BY commit_sha"
      )
      .all();
  const before004 = () =>
    openModel(
      ":memory:",
      migrations.filter(({ id }) => id !== "experiment.004" && id !== "experiment.006")
    ).db;
  const indexes = (db: Database) =>
    db
      .query<{ name: string; sql: string }, []>(
        `SELECT name, sql FROM sqlite_schema
         WHERE type = 'index' AND tbl_name = 'experiment_grades' AND sql IS NOT NULL ORDER BY name`
      )
      .all();

  test("a grade kept before experiment.004 keeps its counts, and its admission becomes unknown", () => {
    const db = before004();
    db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions, points)
       VALUES ('acme/linux-exp-one', 'run-1', 'c1', ?1, ?1, 90, 2)`,
      [at("2026-12-27T06:00:00Z")]
    );
    migrate(db, migrations);
    expect(kept(db)).toEqual([{ registered: null, functions: 90, points: 2 }]);
  });

  test("a model whose experiment.004 already made the admission nullable keeps each grade's admission", () => {
    const { db } = openModel(":memory:", migrations);
    db.run("DELETE FROM schema_migrations WHERE id = 'experiment.006'");
    db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions, points, registered)
       VALUES ('acme/linux-exp-one', 'run-1', 'c1', ?1, ?1, 90, 2, 1)`,
      [at("2026-12-27T06:00:00Z")]
    );
    migrate(db, migrations);
    expect(kept(db)).toEqual([{ registered: 1, functions: 90, points: 2 }]);
  });

  test("the upgrade keeps each index of the grades table", () => {
    const db = before004();
    const before = indexes(db);
    migrate(db, migrations);
    expect([before.length, indexes(db)]).toEqual([1, before]);
  });
});

test("Experiment refresh uses only scoped objects for grade and merge facts", async () => {
  const reads: { surface: string; sql: string; params: Params }[] = [];
  let surface = "";
  const store: StoreReader = async function* <T>(
    sql: string,
    params: Params,
    decode: (row: unknown) => T
  ) {
    reads.push({ surface, sql, params });
    if (sql === cutHostsSql)
      yield decode({
        host: "box-1",
        state: "committed",
        loads: 1,
        batch: 1,
        at: 1,
        block: 1,
        hash: "1",
      });
  };
  const { db } = openModel(":memory:", migrations);
  db.run(
    "INSERT INTO experiment_memberships VALUES ('linux-exp-one', 'box-1', 's1', NULL, 'prover', ?, NULL, '[\"experiment_path\"]')",
    [from]
  );
  db.run("INSERT INTO experiment_read_hosts VALUES ('box-1')");
  const steps = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: "FIXTURE" }, () => refresh(store));
  const cut = { from, to, observedAt: to, previous: null };
  const signal = new AbortController().signal;
  const context: SurfaceStepContext = {
    db,
    generation: surfaceGenerationRead(db, "experiment_memberships"),
    last: {
      generation: "g1",
      observedAt: to,
      completeFrom: at("2026-12-27T06:00:00Z"),
      failedAt: null,
      reason: null,
    },
    budgetEndsAt: Date.now() + surfaceStepBudgetMs,
  };
  for (const step of steps) {
    surface = step.surface;
    await step.prepare(cut, signal, context);
    await step.prepareHistory?.(cut, signal, context);
  }
  expect(steps.map((step) => step.surface)).toContain("experiment-grade-reads:FIXTURE");
  expect(reads.length).toBeGreaterThan(0);
  expect(
    reads.filter(({ sql, params }) =>
      /\b(?:graded_runs|experiment_grade_runs|experiment_grade_run_states)\b/i.test(
        `${sql}\n${JSON.stringify(Object.values(params))}`
      )
    )
  ).toEqual([]);
  const merges = reads.filter((read) => read.surface === "experiment-merges:FIXTURE");
  expect(
    merges.map(({ sql, params }) => ({
      objects: [...new Set(sql.match(/\bevents\s*\.\s*\w+/gi))],
      project: params.project,
      experimentId: params.experiment_id,
      names: Object.keys(params).sort(),
    }))
  ).toEqual([
    {
      objects: ["events.experiment_merge_facts_scoped"],
      project: "FIXTURE",
      experimentId: "linux-exp-one",
      names: ["experiment_id", "project", "since", "until"],
    },
  ]);
  const grades = reads.filter((read) => read.surface === "experiment-grade-reads:FIXTURE");
  expect(
    grades.map(({ sql, params }) => ({
      objects: [...new Set(sql.match(/\bevents\s*\.\s*\w+/gi))],
      project: params.project,
      experimentId: params.experiment_id,
      names: Object.keys(params).sort(),
    }))
  ).toEqual(
    Array.from({ length: 2 }, () => ({
      objects: ["events.experiment_grade_facts_scoped"],
      project: "FIXTURE",
      experimentId: "linux-exp-one",
      names: ["experiment_id", "project", "since", "until"],
    }))
  );
});
