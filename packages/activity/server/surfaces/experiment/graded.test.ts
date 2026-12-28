import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import {
  migrate,
  openModel,
  type RefreshStep,
  type SurfaceStepContext,
  surfaceStepBudgetMs,
} from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import { readGraded } from "./graded";
import { gradesSurface } from "./grades";
import { migrations, refresh } from "./index";

const at = (iso: string) => Date.parse(iso);
const from = at("2026-12-26T12:00:00Z");
const to = at("2026-12-27T12:00:00Z");

function model(read = true) {
  const { db } = openModel(":memory:", migrations);
  if (read)
    db.run("INSERT INTO surface_preparations VALUES (?, 'g1', ?, NULL, NULL, NULL)", [
      gradesSurface,
      to,
    ]);
  return db;
}

type Grade = {
  repo?: string;
  pushed: string;
  functions?: number | null;
  proofs?: number | null;
  links?: number | null;
  points?: number | null;
  registered?: boolean | null;
};

function grades(db: Database, rows: Grade[]) {
  const insert =
    db.query(`INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at,
    functions, proofs, links, points, verified_bytes, registered) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`);
  rows.forEach((row, index) => {
    const pushed = at(row.pushed);
    insert.run(
      row.repo ?? "acme/linux-exp-one",
      `run-${index}`,
      `c${index}`,
      pushed,
      pushed + 600_000,
      row.functions === undefined ? 0 : row.functions,
      row.proofs ?? null,
      row.links ?? null,
      row.points === undefined ? 0 : row.points,
      row.registered === undefined ? 1 : row.registered === null ? null : row.registered ? 1 : 0
    );
  });
}

test("a preparation the removed raw-table grades step left on a kept read model is not read", () => {
  const db = model(false);
  db.run(
    "INSERT INTO surface_preparations VALUES ('experiment-grades', 'g1', ?, NULL, NULL, NULL)",
    [to]
  );
  grades(db, [{ pushed: "2026-12-27T06:00:00Z", functions: 97 }]);
  const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
  expect([graded.repositories, graded.functionsAdded]).toEqual([[], null]);
  expect(graded.reason).not.toBeNull();
});

describe("an experiment's graded change over a window", () => {
  test("runs from the last grade pushed before the window to the newest in it, and covers the window", () => {
    const db = model();
    grades(db, [
      { pushed: "2026-12-26T06:00:00Z", functions: 80 },
      { pushed: "2026-12-26T18:00:00Z", functions: 90 },
      { pushed: "2026-12-27T06:00:00Z", functions: 97, points: 2 },
      { pushed: "2026-12-27T13:00:00Z", functions: 120 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect(graded.reason).toBeNull();
    expect(graded.functionsAdded).toBe(17);
    expect(graded.pointsAdded).toBe(2);
    expect(graded.coversWindow).toBe(true);
    expect(graded.repositories[0]?.before?.commit).toBe("c0");
    expect(graded.repositories[0]?.grades.map((grade) => grade.commit)).toEqual(["c1", "c2"]);
  });

  test("with no grade before the window, it runs from the window's first grade and does not cover it", () => {
    const db = model();
    grades(db, [
      { pushed: "2026-12-26T18:00:00Z", functions: 88 },
      { pushed: "2026-12-27T06:00:00Z", functions: 118 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect(graded.functionsAdded).toBe(30);
    expect(graded.coversWindow).toBe(false);
    expect(graded.repositories[0]?.added?.from).toBe("2026-12-26T18:00:00.000Z");
  });

  test("a count the grader did not check stays unknown, and the others still add up", () => {
    const db = model();
    grades(db, [
      { pushed: "2026-12-26T06:00:00Z", functions: null, points: 0 },
      { pushed: "2026-12-27T03:00:00Z", functions: null, points: 2 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect(graded.functionsAdded).toBeNull();
    expect(graded.pointsAdded).toBe(2);
  });

  test("a repository the registry names no grade of makes every total unknown, and names it", () => {
    const db = model();
    grades(db, [{ pushed: "2026-12-27T06:00:00Z", functions: 5 }]);
    const graded = readGraded(db, ["linux-exp-one", "linux-exp-two"], from, to, "acme");
    expect(graded.functionsAdded).toBeNull();
    expect(graded.pointsAdded).toBeNull();
    expect(graded.coversWindow).toBe(false);
    expect(graded.reason).toContain("linux-exp-two");
    expect(graded.reason).not.toContain("linux-exp-one");
  });

  test("a grade of another owner's repository with the same name is not read", () => {
    const db = model();
    grades(db, [
      { pushed: "2026-12-26T06:00:00Z", functions: 80 },
      { pushed: "2026-12-27T06:00:00Z", functions: 90 },
      { repo: "other/linux-exp-one", pushed: "2026-12-26T18:00:00Z", functions: 500 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect({
      repositories: graded.repositories.map((repository) => repository.repo),
      functionsAdded: graded.functionsAdded,
    }).toEqual({ repositories: ["acme/linux-exp-one"], functionsAdded: 10 });
  });

  test("with no repository owner configured, every total is unknown and the reason names ACTIVITY_EXPERIMENT_REPOSITORY_OWNER", () => {
    const db = model();
    grades(db, [{ pushed: "2026-12-27T06:00:00Z", functions: 5 }]);
    const graded = readGraded(db, ["linux-exp-one"], from, to, undefined);
    expect(graded.functionsAdded).toBeNull();
    expect(graded.reason).toContain("ACTIVITY_EXPERIMENT_REPOSITORY_OWNER");
  });

  test("a scope with an experiment that names no repository makes every total unknown, and names it", () => {
    const db = model();
    grades(db, [
      { pushed: "2026-12-26T06:00:00Z", functions: 80 },
      { pushed: "2026-12-27T06:00:00Z", functions: 90 },
    ]);
    const mixed = readGraded(db, ["linux-exp-one", "pine-two"], from, to, "acme");
    expect({
      functionsAdded: mixed.functionsAdded,
      pointsAdded: mixed.pointsAdded,
      coversWindow: mixed.coversWindow,
    }).toEqual({ functionsAdded: null, pointsAdded: null, coversWindow: false });
    expect(mixed.reason).toContain("pine-two");
    expect(mixed.reason).not.toContain("linux-exp-one");
    const alone = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect({ functionsAdded: alone.functionsAdded, reason: alone.reason }).toEqual({
      functionsAdded: 10,
      reason: null,
    });
  });

  test("before any refresh read the grades, every count is unknown", () => {
    const graded = readGraded(model(false), ["linux-exp-one"], from, to, "acme");
    expect({
      repositories: graded.repositories,
      functionsAdded: graded.functionsAdded,
      pointsAdded: graded.pointsAdded,
      coversWindow: graded.coversWindow,
    }).toEqual({ repositories: [], functionsAdded: null, pointsAdded: null, coversWindow: false });
    expect(graded.reason).not.toBeNull();
  });
});

describe("grades whose run the grade registry does not admit", () => {
  const twoGrades = (registered: boolean | null): Grade[] => [
    { pushed: "2026-12-26T06:00:00Z", functions: 80, proofs: 82, links: 81, points: 1 },
    { pushed: "2026-12-27T06:00:00Z", functions: 90, proofs: 92, links: 91, points: 2, registered },
  ];

  test("show every count as unknown, with the grade's own reason, and keep the totals unknown", () => {
    const db = model();
    grades(db, twoGrades(false));
    const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect(graded.repositories[0]?.grades[0]).toMatchObject({
      commit: "c1",
      functions: null,
      proofs: null,
      links: null,
      points: null,
    });
    expect(graded.repositories[0]?.grades[0]?.reason).not.toBeNull();
    expect(graded.repositories[0]?.before).toMatchObject({
      functions: 80,
      points: 1,
      reason: null,
    });
    expect(graded.repositories[0]?.added).toMatchObject({ functions: null, points: null });
    expect({ functionsAdded: graded.functionsAdded, pointsAdded: graded.pointsAdded }).toEqual({
      functionsAdded: null,
      pointsAdded: null,
    });
    expect(graded.reason).not.toBeNull();
  });

  test("its control: the same grades with the run registered add up, with no reason", () => {
    const db = model();
    grades(db, twoGrades(true));
    const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect({
      functionsAdded: graded.functionsAdded,
      pointsAdded: graded.pointsAdded,
      reason: graded.reason,
    }).toEqual({ functionsAdded: 10, pointsAdded: 1, reason: null });
    expect(graded.repositories[0]?.grades[0]?.reason).toBeNull();
  });

  test("an unregistered grade before the window keeps the totals unknown, with a reason", () => {
    const db = model();
    grades(db, [
      { pushed: "2026-12-26T06:00:00Z", functions: 80, registered: false },
      { pushed: "2026-12-27T06:00:00Z", functions: 90 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
    expect(graded.functionsAdded).toBeNull();
    expect(graded.reason).not.toBeNull();
  });

  test("a grade whose admission is not known yet reads unknown, for a reason other than a refused run", () => {
    const refused = model();
    grades(refused, twoGrades(false));
    const unchecked = model();
    grades(unchecked, twoGrades(null));
    const [refusedGrade, uncheckedGrade] = [refused, unchecked].map(
      (db) => readGraded(db, ["linux-exp-one"], from, to, "acme").repositories[0]?.grades[0]
    );
    expect(uncheckedGrade).toMatchObject({ functions: null, points: null });
    expect(uncheckedGrade?.reason).not.toBeNull();
    expect(uncheckedGrade?.reason).not.toBe(refusedGrade?.reason);
  });
});

describe("a read model that applied an earlier experiment.004", () => {
  const kept = (db: Database) =>
    readGraded(db, ["linux-exp-one"], from, to, "acme").repositories[0]?.grades[0];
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

  test("a grade kept before experiment.004 reads its admission unknown", () => {
    const db = before004();
    db.run("INSERT INTO surface_preparations VALUES (?, 'g1', ?, NULL, NULL, NULL)", [
      gradesSurface,
      to,
    ]);
    db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions, points)
       VALUES ('acme/linux-exp-one', 'run-1', 'c1', ?1, ?1, 90, 2)`,
      [at("2026-12-27T06:00:00Z")]
    );
    migrate(db, migrations);
    const unchecked = model();
    grades(unchecked, [
      { pushed: "2026-12-27T06:00:00Z", functions: 90, points: 2, registered: null },
    ]);
    expect(kept(db)).toMatchObject({ functions: null, points: null });
    expect(kept(db)?.reason).toBe(kept(unchecked)?.reason ?? "");
  });

  test("a model whose experiment.004 already made the admission nullable keeps each grade's admission", () => {
    const db = model();
    db.run("DELETE FROM schema_migrations WHERE id = 'experiment.006'");
    grades(db, [{ pushed: "2026-12-27T06:00:00Z", functions: 90, points: 2, registered: true }]);
    migrate(db, migrations);
    expect(kept(db)).toMatchObject({ functions: 90, points: 2, reason: null });
  });

  test("the upgrade keeps each index of the grades table", () => {
    const db = before004();
    const before = indexes(db);
    migrate(db, migrations);
    expect([before.length, indexes(db)]).toEqual([1, before]);
  });
});

test("a grade's counts it does not hold read unknown, never zero", () => {
  const db = model();
  grades(db, [
    { pushed: "2026-12-27T03:00:00Z", functions: 3, proofs: null, links: null, points: null },
    {
      pushed: "2026-12-27T06:00:00Z",
      functions: 5,
      proofs: 6,
      links: 5,
      points: 1,
      registered: false,
    },
  ]);
  const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
  expect(
    graded.repositories[0]?.grades.map(({ functions, proofs, links, points }) => ({
      functions,
      proofs,
      links,
      points,
    }))
  ).toEqual([
    { functions: 3, proofs: null, links: null, points: null },
    { functions: null, proofs: null, links: null, points: null },
  ]);
  expect(graded.repositories[0]?.added).toMatchObject({ functions: null, points: null });
  expect(graded.reason).not.toBeNull();
});

test("no Experiment refresh step reads graded_runs as it prepares or fills history, the merge facts step names only events.experiment_merge_facts_scoped, and the grades read unknown with a reason", async () => {
  const reads: { surface: string; sql: string; params: Params }[] = [];
  let surface = "";
  const store: StoreReader = async function* (sql: string, params: Params) {
    reads.push({ surface, sql, params });
    yield* [];
  };
  const db = model(false);
  db.run(
    "INSERT INTO experiment_memberships VALUES ('linux-exp-one', 'box-1', 's1', NULL, 'prover', ?, NULL, '[\"experiment_path\"]')",
    [from]
  );
  db.run("INSERT INTO experiment_read_hosts VALUES ('box-1')");
  const saved = {
    owner: process.env.ACTIVITY_EXPERIMENT_REPOSITORY_OWNER,
    project: process.env.ACTIVITY_EXPERIMENT_PROJECT,
  };
  process.env.ACTIVITY_EXPERIMENT_REPOSITORY_OWNER = "acme";
  process.env.ACTIVITY_EXPERIMENT_PROJECT = "LINUX";
  let steps: readonly RefreshStep[];
  try {
    steps = refresh(store);
  } finally {
    for (const [name, value] of [
      ["ACTIVITY_EXPERIMENT_REPOSITORY_OWNER", saved.owner],
      ["ACTIVITY_EXPERIMENT_PROJECT", saved.project],
    ] as const)
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
  }
  const cut = { from, to, previous: null };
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
  const merges = reads.filter((read) => read.surface === "experiment-merges");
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
      project: "LINUX",
      experimentId: "linux-exp-one",
      names: ["experiment_id", "project", "since", "until"],
    },
  ]);
  const graded = readGraded(db, ["linux-exp-one"], from, to, "acme");
  expect({ repositories: graded.repositories, functionsAdded: graded.functionsAdded }).toEqual({
    repositories: [],
    functionsAdded: null,
  });
  expect(graded.reason).not.toBeNull();
});
