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
import { prepareSurfaces, writeSurfaces } from "../../model/surface-steps";
import { type Params, type StoreReader, StoreResponseError } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Experiment } from "./contract";
import { gradesSurface, gradesSurfaceOf } from "./grades";
import { migrations, refresh, routes } from "./index";
import { withSettings } from "./settings.fixture";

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

  function routeModel() {
    const model = openModel(":memory:", migrations);
    model.db.run(
      `UPDATE generation SET id = 'g', start_at = ?1, end_at = ?2, observed_at = ?2 + 300000,
        published_at = ?2 + 300000, session_spans_generation_id = 'g',
        work_sums_generation_id = 'g', uncounted_work_generation_id = 'g'`,
      [day.from, day.to]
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
        day.to,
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
    const read = result.status === 200 ? (JSON.parse(body) as Experiment) : null;
    return {
      status: result.status,
      sessions: read?.total.sessions,
      graded: read?.graded,
      source: read?.sources.grades,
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

  const project = "FIREFLY";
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
    run_key: "saved-attempt",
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
      run_id: commit,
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
    expect(response.source).toEqual({ observedAt: new Date(observe).toISOString(), reason: null });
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
            ]
      )
    );
    const response = await answer(model, launch, undefined, project, {
      from: "2026-12-26T00:00:00.999999999Z",
      to: "2026-12-26T00:00:01.001000001Z",
    });
    expect(response.graded?.repositories[0]?.grades.map(({ commit }) => commit)).toEqual([
      "first-covered-point",
    ]);
  });

  test("a covered sub-millisecond window at the end of a source piece has no pushes", async () => {
    using model = routeModel();
    await publish(model.db, standIn(listed([grade("outside", day.to - 1, 9, 1)])));
    const response = await answer(model, launch, undefined, project, {
      from: "2026-12-26T23:59:59.999000001Z",
      to: "2026-12-27T00:00:00.000Z",
    });
    expect(response.graded).toMatchObject({ repositories: [], reason: null });
    expect(response.source?.observedAt).toBe(new Date(observe).toISOString());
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
    expect(covered.graded).toMatchObject({ repositories: [], reason: null });
    expect(covered.source).toMatchObject({ observedAt: new Date(observe).toISOString() });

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
    expect(kept.graded?.reason).toContain("HTTP 403");
    expect(JSON.stringify(kept)).not.toContain("private exception payload");
    expect(kept.source?.observedAt).toBe(covered.source?.observedAt as string);

    const otherProject = await answer(model, launch, undefined, "OTHER");
    expect(otherProject.source?.observedAt).toBeNull();
    expect(otherProject.graded?.reason).not.toBe(kept.graded?.reason as string);
  });

  test("reports an empty answer of the scoped function as unknown", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(() => [])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.repositories).toEqual([]);
    expect(response.graded?.reason).toContain("no measure");
  });

  test("cannot use a shorter listing or a different measure to establish coverage", async () => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(() => [
        coverage({ covered_until: day.to - hour }),
        coverage({ measure: "another-measure" }),
      ])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.repositories).toEqual([]);
    expect(response.graded?.functionsAdded).toBeNull();
    expect(response.graded?.reason).toBeTruthy();
  });

  test("a zero-length listing keeps its provider's coverage reason", async () => {
    using model = routeModel();
    const reason = "The fixture's signed listing has not finished.";
    await publish(
      model.db,
      standIn(() => [coverage({ covered_from: day.from, covered_until: day.from, reason })])
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.reason).toBe(reason);
  });

  test("current pieces assigned to different attempts cannot replace the prior scoped grades", async () => {
    using model = routeModel();
    await publish(model.db, standIn(listed([grade("kept", day.from, 7, 1)])));
    await publish(
      model.db,
      standIn((params) => [
        coverage({
          covered_from: params.since,
          covered_until: params.until,
          ...(Number(params.since) >= day.from + week ? { run_key: "another-attempt" } : {}),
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
    expect(response.graded?.reason).toContain("malformed");
    expect(response.source?.observedAt).toBe(new Date(observe).toISOString());
  });

  test.each([
    [new StoreResponseError(500, 46, "private exception payload"), "does not hold"],
    [new StoreResponseError(500, 60, "private exception payload"), "does not hold"],
    [new StoreResponseError(403, 497, "private exception payload"), "refused"],
    [new StoreResponseError(500, 159, "private exception payload"), "timed out"],
    [new SyntaxError("private exception payload"), "malformed"],
  ])("explains an unread scoped source as %s", async (error, reason) => {
    using model = routeModel();
    await publish(
      model.db,
      standIn(() => {
        throw error;
      })
    );
    const response = await answer(model, launch, undefined, project);
    expect(response.graded?.reason).toContain(reason);
    expect(response.source?.observedAt).toBeNull();
    expect(JSON.stringify(response)).not.toContain("private exception payload");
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
  const store: StoreReader = async function* (sql: string, params: Params) {
    reads.push({ surface, sql, params });
    yield* [];
  };
  const { db } = openModel(":memory:", migrations);
  db.run(
    "INSERT INTO experiment_memberships VALUES ('linux-exp-one', 'box-1', 's1', NULL, 'prover', ?, NULL, '[\"experiment_path\"]')",
    [from]
  );
  db.run("INSERT INTO experiment_read_hosts VALUES ('box-1')");
  const steps = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: "FIREFLY" }, () => refresh(store));
  const cut = { from, to, observedAt: to, previous: null };
  const signal = new AbortController().signal;
  const context: SurfaceStepContext = {
    db,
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
  expect(steps.map((step) => step.surface)).toContain(gradesSurfaceOf("FIREFLY"));
  expect(reads.length).toBeGreaterThan(0);
  expect(
    reads.filter(({ sql, params }) =>
      /\b(?:graded_runs|experiment_grade_runs|experiment_grade_run_states)\b/i.test(
        `${sql}\n${JSON.stringify(Object.values(params))}`
      )
    )
  ).toEqual([]);
  const merges = reads.filter((read) => read.surface === "experiment-merges:FIREFLY");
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
      project: "FIREFLY",
      experimentId: "linux-exp-one",
      names: ["experiment_id", "project", "since", "until"],
    },
  ]);
  const grades = reads.filter((read) => read.surface === gradesSurfaceOf("FIREFLY"));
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
      project: "FIREFLY",
      experimentId: "linux-exp-one",
      names: ["experiment_id", "project", "since", "until"],
    }))
  );
});
