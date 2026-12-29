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
import type { Params, StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Experiment } from "./contract";
import { readGraded } from "./graded";
import { gradesSurface } from "./grades";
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

  async function answer(model: Model, experiment: string, owner: string | undefined) {
    const dependencies: Pick<SurfaceDependencies, "model"> = { model };
    const runner = withOwner(owner, () => routeRunner(routes(dependencies as SurfaceDependencies)));
    const result = await runner.run(
      new Request(
        `http://activity/api/experiment?experiment=${experiment}&from=${window.from}&to=${window.to}`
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

test("no Experiment refresh step reads graded_runs as it prepares or fills history, the merge facts step names only events.experiment_merge_facts_scoped, and the grades read unknown with a reason", async () => {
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
  const steps = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: "FIXTURE" }, () => refresh(store));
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
  expect(steps.map((step) => step.surface)).not.toContain(gradesSurface);
  expect(reads.length).toBeGreaterThan(0);
  expect(
    reads.filter(({ sql, params }) =>
      /\bgraded_runs\b/i.test(`${sql}\n${JSON.stringify(Object.values(params))}`)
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
  const graded = readGraded();
  expect({ repositories: graded.repositories, functionsAdded: graded.functionsAdded }).toEqual({
    repositories: [],
    functionsAdded: null,
  });
  expect(graded.reason).not.toBeNull();
});
