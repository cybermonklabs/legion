import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { experimentItemSchema } from "../../../shared/experiment-api";
import { routeRunner } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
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
import { timeSplitSql } from "../../sources/time-split-reads";
import type { SurfaceDependencies } from "../../surface-modules";
import { gradesSurface, gradesSurfaceOf } from "./grades";
import { migrations, refresh, routes } from "./index";
import { issueCoverageSql } from "./issue-time";
import { recordStored } from "./read.fixture";
import { withSettings } from "./settings.fixture";
import { experimentSurface } from "./storage";

const at = (iso: string) => Date.parse(iso);
const hour = 3_600_000;
const from = at("2026-12-26T12:00:00Z");
const to = at("2026-12-27T12:00:00Z");

describe("the Experiment route's grades, whatever a kept read model holds", () => {
  const window = { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
  const day = { from: at(window.from), to: at(window.to) };
  const experiments = ["exp-a", "exp-one"] as const;
  const legacyCommits = ["legacy-before-window", "legacy-in-window"] as const;

  function provedRouteModel(end = day.to) {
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
    // The label route reads a project's label of each launch, on the launch's own sessions.
    for (const key of ["FIXTURE", "OTHER"]) {
      model.db.run(
        "INSERT INTO issues (issue_key, project, title, status) VALUES (?, ?, 'An issue', 'todo')",
        [`${key}-1`, key]
      );
      model.db.run(
        `INSERT INTO experiment_memberships
           (experiment_id, host, session_id, title, role, started_at, ended_at, evidence)
         SELECT ? || '/experiment:' || experiment_id, host, session_id, title, role, started_at,
           ended_at, '["issue_label"]'
         FROM experiment_memberships WHERE instr(experiment_id, '/') = 0`,
        [key]
      );
    }
    proveMembership(model);
    return Object.assign(model, { [Symbol.dispose]: () => model.close() });
  }

  const signedGrades = (db: Database) =>
    db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions,
         proofs, links, points, registered)
       VALUES ('acme/exp-a', 'run-1', ?1, ?3, ?3, 4071, 4080, 4075, 7, 1),
         ('acme/exp-a', 'run-2', ?2, ?4, ?4, 4213, 4220, 4216, 9, 1)`,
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

  /** The item route's status, body and parsed item for the selected window and label. */
  async function served(
    model: Model,
    selected: { from: string; to: string } = window,
    experiment: string = launch,
    key: string = project
  ) {
    const dependencies: Pick<SurfaceDependencies, "model"> = { model };
    const runner = routeRunner(routes(dependencies as SurfaceDependencies));
    const label = encodeURIComponent(`experiment:${experiment}`);
    const result = await runner.run(
      new Request(
        `http://activity/api/v2/projects/${key}/activity/experiments/${label}?${new URLSearchParams(selected)}`
      ),
      "test",
      new AbortController().signal
    );
    const body = String(result.body);
    const item = result.status === 200 ? experimentItemSchema.parse(JSON.parse(body)) : null;
    return { status: result.status, body, item };
  }

  async function answer(...selection: Parameters<typeof served>) {
    const { status, body, item } = await served(...selection);
    return {
      status,
      sessions: item?.total.sessions,
      grades: item?.grades,
      source: item?.sources.grades,
      sources: item?.sources,
      notes: item?.notes,
      shown: legacyCommits.filter((commit) => body.includes(commit)),
    };
  }

  test("signed grade rows never reach the answer, under any preparation the model keeps", async () => {
    const answers = [];
    for (const [state, plant] of Object.entries(states)) {
      using model = provedRouteModel();
      plant(model.db);
      const rows = model.db
        .query<{ n: number }, []>(
          "SELECT count(*) AS n FROM experiment_grades WHERE registered = 1"
        )
        .get()?.n;
      answers.push({ state, rows, ...(await answer(model, window, "exp-a", project)) });
    }
    const [unread] = answers;
    expect(unread?.grades).toEqual({
      measures: [],
      reason: "the selected experiment's scoped grades have not been read",
    });
    expect(answers).toEqual(
      Object.keys(states).map((state) => ({
        state,
        rows: state === "no grade data" ? 0 : 2,
        status: 200,
        sessions: 1,
        grades: unread?.grades,
        notes: unread?.notes,
        source: unread?.source,
        sources: unread?.sources,
        shown: [],
      }))
    );
  });

  test("the grades are the same for any experiment ID", async () => {
    using model = provedRouteModel();
    keptPreparation(model.db);
    const answers = [];
    for (const experiment of experiments)
      answers.push({ experiment, ...(await answer(model, window, experiment, project)) });
    const unread = await (async () => {
      using fresh = provedRouteModel();
      return await answer(fresh, window, "exp-a", project);
    })();
    expect(
      answers.map(({ experiment, status, sessions, grades, shown }) => ({
        experiment,
        status,
        sessions,
        grades,
        shown,
      }))
    ).toEqual(
      experiments.map((experiment) => ({
        experiment,
        status: 200,
        sessions: 1,
        grades: unread.grades,
        shown: [],
      }))
    );
  });

  const project = "FIXTURE";
  const launch = "exp-a";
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
  const runOf = (commit: string) => Bun.hash.crc32(commit) + 1;
  // A fixture push's commit as the grade listing names it, and the revision the recorder writes
  // for it (`sample.revision12`: its first 12 hex digits as a number), so the record finds the push.
  const commitOf = (name: string) => new Bun.CryptoHasher("sha1").update(name).digest("hex");
  const revisionOf = (name: string) => Number.parseInt(commitOf(name).slice(0, 12), 16);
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
      run_id: String(runOf(commit)),
      run_attempt: 1,
      result_count: 1,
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
    using model = provedRouteModel();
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
    const response = await answer(model, {
      from: "2026-12-26T00:00:00.999999999Z",
      to: "2026-12-26T00:00:01.002Z",
    });
    expect(response.status).toBe(200);
    expect(response.grades).toEqual({
      measures: [
        expect.objectContaining({
          measure: "boot",
          before: expect.objectContaining({ commit: "last-before" }),
          runs: [
            expect.objectContaining({
              commit: "first-in",
              build_functions: 20,
              build_proofs: 30,
              build_links: 40,
              points: 2,
            }),
            expect.objectContaining({
              commit: "last-in",
              build_functions: 29,
              build_proofs: 39,
              build_links: 49,
              points: 4,
            }),
          ],
          added: {
            build_functions: 19,
            points: 3,
            from: "2026-12-26T00:00:00.999Z",
            through: "2026-12-26T00:00:01.001Z",
            covers_window: true,
          },
          reason: null,
        }),
      ],
      reason: null,
    });
    expect(response.shown).toEqual([]);
    expect(response.source).toEqual({
      observed_at: new Date(observe).toISOString(),
      version: window.to,
      published_at: window.to,
      reason: null,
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

  // The record counts between the pushes the grade listing names (`readGraded` gives them), each
  // found by its revision, and only where each one's grade stands. So where the grade facts view
  // and the record both give the grader's point count, the two agree, and otherwise both are
  // unknown. The view carries no function verdicts (`gradesSql` in grades.ts reads `checked`,
  // `totals` and `evidence` only), so the point count is the one to compare.
  type Listed = {
    name: string;
    at: number;
    points: number;
    grade?: Record<string, unknown>;
    reading?: Record<string, number> | null;
    step?: number;
  };
  async function listedAndRecorded(
    pushes: Listed[],
    options: { loadedAt?: number; observedAt?: number; recordReadAt?: number } = {}
  ) {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(
        listed(
          pushes.map(({ name, at, points, grade: fields }) => ({
            ...grade(commitOf(name), at, 100, points),
            ...(options.loadedAt === undefined ? {} : { loaded_at: String(options.loadedAt) }),
            ...fields,
          }))
        )
      ),
      "g",
      options.observedAt ?? observe
    );
    recordStored(model, {
      experiment: `${project}/experiment:${launch}`,
      recordExperiment: launch,
      readings: pushes.flatMap(({ name, at, points, reading, step }, index) =>
        reading === null
          ? []
          : [
              {
                at,
                step: step ?? index + 1,
                values: reading ?? {
                  "checked.points": points,
                  "checked.built.functions": 100,
                  "sample.revision12": revisionOf(name),
                },
              },
            ]
      ),
      observedAt: options.recordReadAt ?? observe,
    });
    const { status, item, body } = await served(model);
    expect([status, status === 200 ? "" : body.slice(0, 500)]).toEqual([200, ""]);
    return { graded: item?.grades.measures[0], record: item?.proofs.points };
  }
  const resultMissing = {
    state: "unknown",
    reason: "result_missing",
    result_count: 0,
    graded_at: null,
  };
  // The faults of a listed push that each parity case also meets. "failed": a red grading run
  // whose collector counted, so the recorder wrote its counts (`grade_failed`). "grading": a push
  // CI is still grading, with no result yet, so the record holds no reading of it. "not graded": a
  // push whose collector evidence is not ok, which the recorder writes with its build counts and
  // its not-graded mark but no point count.
  type Fault = "failed" | "grading" | "not graded";
  const faultReason: Record<Fault, string> = {
    failed: "no grade that stands (the grade failed)",
    grading: "no grade that stands (the run has no standing grade: unknown, result_missing)",
    "not graded": "no grade that stands (the grade lacks complete collector evidence)",
  };
  const faulted = (push: Listed, fault: Fault): Listed =>
    fault === "failed"
      ? { ...push, grade: { ...push.grade, grade_failed: 1 } }
      : fault === "grading"
        ? { ...push, grade: { ...push.grade, ...resultMissing }, reading: null }
        : {
            ...push,
            grade: { ...push.grade, evidence: { build: "ok", collector: "missing" } },
            reading: {
              "checked.built.functions": 100,
              "ci.not_graded": 1,
              "sample.revision12": revisionOf(push.name),
            },
          };
  /** Serves `pushes` through both stores, with `fault` at the push named `at`. */
  async function bothWith(pushes: Listed[], at: string, fault: Fault | null) {
    const served = await listedAndRecorded(
      pushes.map((push) => (fault !== null && push.name === at ? faulted(push, fault) : push))
    );
    const { graded, record } = served;
    // Where both are known, they run between the same two pushes.
    if (record?.added !== null && record?.added !== undefined)
      expect([record.from, record.through, record.covers_window]).toEqual([
        graded?.added?.from ?? null,
        graded?.added?.through ?? null,
        graded?.added?.covers_window ?? null,
      ]);
    return { points: graded?.added?.points ?? null, added: record?.added, record };
  }
  /** Where the fault leaves both counts unknown, the record's reason names it. */
  const namesFault = (record: { reason: string | null } | undefined, fault: Fault | null) => {
    if (fault !== null) expect(record?.reason).toContain(faultReason[fault]);
  };
  type Case = [string, string, string, Fault | null, number | null];

  const window4: Listed[] = [
    { name: "standing", at: day.from - 6 * hour, points: 10 },
    { name: "first-in", at: day.from + 2 * hour, points: 12 },
    { name: "fell", at: day.from + 5 * hour, points: 9 },
    { name: "last-in", at: day.from + 9 * hour, points: 17 },
  ];
  const shapes: Record<string, string[]> = {
    "a standing push before the window": ["standing", "first-in", "fell", "last-in"],
    "only the window's pushes": ["first-in", "fell", "last-in"],
    "a count that falls by the window's end": ["standing", "first-in", "fell"],
  };
  const shaped: Case[] = [
    ["a standing push before the window", "every push graded", "", null, 7],
    ["a standing push before the window", "a failed grade at last-in", "last-in", "failed", null],
    [
      "a standing push before the window",
      "a push still grading at last-in",
      "last-in",
      "grading",
      null,
    ],
    ["a standing push before the window", "a failed grade at standing", "standing", "failed", null],
    [
      "a standing push before the window",
      "a push still grading at standing",
      "standing",
      "grading",
      null,
    ],
    ["only the window's pushes", "every push graded", "", null, 5],
    ["only the window's pushes", "a failed grade at last-in", "last-in", "failed", null],
    ["only the window's pushes", "a push still grading at last-in", "last-in", "grading", null],
    ["only the window's pushes", "a failed grade at first-in", "first-in", "failed", null],
    // A push still grading is not a graded push, so the next graded push starts both counts.
    ["only the window's pushes", "a push still grading at first-in", "first-in", "grading", 8],
    ["a count that falls by the window's end", "every push graded", "", null, -1],
    ["a count that falls by the window's end", "a failed grade at fell", "fell", "failed", null],
    [
      "a count that falls by the window's end",
      "a push still grading at fell",
      "fell",
      "grading",
      null,
    ],
  ];
  test.each(shaped)(
    "with %s and %s, the grades' added points are the record's",
    async (shape, _, at, fault, expected) => {
      const pushes = window4.filter(({ name }) => shapes[shape]?.includes(name));
      const { points, added, record } = await bothWith(pushes, at, fault);
      expect([points, added]).toEqual([expected, expected]);
      if (expected === null) namesFault(record, fault);
    }
  );

  // Neither store lets an older push stand in for an endpoint push whose grade does not stand.
  const older: Listed[] = [{ name: "older", at: day.from - 30 * hour, points: 8 }, ...window4];
  const endpoints: Case[] = [
    ["every push graded (control)", "", "", null, 7],
    ["the window's newest push", "CI did not grade", "last-in", "not graded", null],
    ["the window's newest push", "its grade failed", "last-in", "failed", null],
    ["the window's newest push", "CI is still grading it", "last-in", "grading", null],
    [
      "the newest push in the seven days before",
      "CI did not grade",
      "standing",
      "not graded",
      null,
    ],
    ["the newest push in the seven days before", "its grade failed", "standing", "failed", null],
    [
      "the newest push in the seven days before",
      "CI is still grading it",
      "standing",
      "grading",
      null,
    ],
  ];
  test.each(endpoints)(
    "at %s, where %s, the grades and the record agree on the points",
    async (_, __, at, fault, expected) => {
      const { points, added, record } = await bothWith(older, at, fault);
      expect([points, added]).toEqual([expected, expected]);
      namesFault(record, fault);
    }
  );

  // With no push in the seven days before the window, both stores start from the window's oldest
  // graded push, and neither lets a later push stand in where its grade does not stand.
  const unstarted: Listed[] = [
    { name: "oldest-in", at: day.from + hour, points: 8 },
    { name: "first-in", at: day.from + 2 * hour, points: 12 },
    { name: "last-in", at: day.from + 9 * hour, points: 17 },
  ];
  const oldest: Case[] = [
    ["every push graded (control)", "", "", null, 9],
    ["the window's oldest push", "CI did not grade", "oldest-in", "not graded", null],
    ["the window's oldest push", "its grade failed", "oldest-in", "failed", null],
    // A push still grading is not a graded push, so the next graded push starts both counts.
    ["the window's oldest push", "CI is still grading it", "oldest-in", "grading", 5],
    ["the window's newest push", "its grade failed", "last-in", "failed", null],
    ["the window's newest push", "CI is still grading it", "last-in", "grading", null],
  ];
  test.each(oldest)(
    "with no push before the window, at %s, where %s, the grades and the record agree on the points",
    async (_, __, at, fault, expected) => {
      const { points, added, record } = await bothWith(unstarted, at, fault);
      expect([points, added]).toEqual([expected, expected]);
      if (expected === null) namesFault(record, fault);
    }
  );

  const aged = (age: number): Listed[] => [
    { name: "ancient", at: day.from - age, points: 3 },
    { name: "first-in", at: day.from + 2 * hour, points: 12 },
    { name: "last-in", at: day.from + 9 * hour, points: 17 },
  ];
  test.each([
    [
      "a push a millisecond older than the seven days before the window starts neither",
      week + 1,
      "",
      null,
      5,
      false,
    ],
    ["a push exactly seven days before the window starts both", week, "", null, 14, true],
    [
      "a push exactly seven days old whose grade failed starts neither",
      week,
      "ancient",
      "failed",
      null,
      null,
    ],
    [
      "a push exactly seven days old that CI is still grading starts neither",
      week,
      "ancient",
      "grading",
      null,
      null,
    ],
    [
      "a failed grade older than the seven days does not matter to either",
      week + 1,
      "ancient",
      "failed",
      5,
      false,
    ],
    [
      "a failed grade at the window's newest push ends neither",
      week + 1,
      "last-in",
      "failed",
      null,
      null,
    ],
    [
      "a window's newest push still grading ends neither",
      week + 1,
      "last-in",
      "grading",
      null,
      null,
    ],
  ] as [string, number, string, Fault | null, number | null, boolean | null][])(
    "%s store's count",
    async (_, age, at, fault, expected, covers) => {
      const { points, added, record } = await bothWith(aged(age), at, fault);
      expect([points, added]).toEqual([expected, expected]);
      if (expected === null) namesFault(record, fault);
      expect(record?.covers_window ?? null).toBe(covers);
    }
  );

  test("a newest push whose grading saved no result gives no record count, as it gives no grade", async () => {
    const pushes: Listed[] = [
      { name: "standing", at: day.from - 6 * hour, points: 10 },
      { name: "first-in", at: day.from + 2 * hour, points: 10 },
      { name: "last-in", at: day.from + 9 * hour, points: 17, grade: resultMissing, reading: null },
    ];
    const { graded, record } = await listedAndRecorded(pushes);
    expect([graded?.added?.points ?? null, record?.added]).toEqual([null, null]);
    expect(record?.reason).toContain(
      `the CI grades give the window's newest push, ${commitOf("last-in").slice(0, 12)} at ${new Date(day.from + 9 * hour).toISOString()}, ${faultReason.grading}`
    );
    // Control: graded and recorded, both stores give the same change.
    const control = await listedAndRecorded(
      pushes.map((push) => ({ ...push, grade: undefined, reading: undefined }))
    );
    expect([control.graded?.added?.points, control.record?.added]).toEqual([7, 7]);
    expect(control.record?.reason).toBeNull();
  });

  test("a standing push whose grading saved no result gives no record count, and an older push does not stand in", async () => {
    const pushes: Listed[] = [
      { name: "older", at: day.from - 30 * hour, points: 8 },
      {
        name: "standing",
        at: day.from - 6 * hour,
        points: 10,
        grade: resultMissing,
        reading: null,
      },
      { name: "first-in", at: day.from + 2 * hour, points: 12 },
      { name: "last-in", at: day.from + 9 * hour, points: 17 },
    ];
    const { graded, record } = await listedAndRecorded(pushes);
    expect([graded?.added?.points ?? null, record?.added]).toEqual([null, null]);
    expect(record?.reason).toContain(
      `the CI grades give the newest push in the seven days before the window, ${commitOf("standing").slice(0, 12)}`
    );
  });

  test("a push CI has not graded yet, in a window that ends before the record's read, gives no record count", async () => {
    const pushes: Listed[] = [
      { name: "standing", at: day.from - 6 * hour, points: 10 },
      { name: "first-in", at: day.from + 2 * hour, points: 12 },
      {
        name: "pending",
        at: day.to - hour,
        points: 0,
        grade: {
          state: "pending",
          graded_at: null,
          grade_failed: null,
          result_count: null,
          checked: {},
          evidence: {},
        },
        reading: null,
      },
    ];
    const { graded, record } = await listedAndRecorded(pushes);
    expect([graded?.added?.points ?? null, record?.added]).toEqual([null, null]);
    expect(record?.reason).toContain(
      `${commitOf("pending").slice(0, 12)} at ${new Date(day.to - hour).toISOString()}, no grade that stands (the run has no standing grade)`
    );
    // Control: without the pending push, the two agree.
    const control = await listedAndRecorded(pushes.slice(0, 2));
    expect([control.graded?.added?.points, control.record?.added]).toEqual([2, 2]);
  });

  test("a push CI graded after the record's last read gives no record count, while the grades count it", async () => {
    const late = (fields: Record<string, unknown>) =>
      listedAndRecorded(
        [
          { name: "standing", at: day.from - 6 * hour, points: 10 },
          { name: "first-in", at: day.from + 2 * hour, points: 12 },
          {
            name: "late",
            at: day.to - hour,
            points: 17,
            grade: { graded_at: String(day.to + 3 * hour), ...fields },
            reading: null,
          },
        ],
        {
          loadedAt: day.to + 3.5 * hour,
          observedAt: day.to + 4 * hour,
          recordReadAt: day.to + 2 * hour,
        }
      );
    const { graded, record } = await late({});
    expect([graded?.added?.points, record?.added]).toEqual([7, null]);
    expect(record?.reason).toContain("the record holds no reading of the window's newest push");
    // Where that late grade failed, or CI is still grading the push, neither store counts it.
    for (const [fields, words] of [
      [{ grade_failed: 1 }, faultReason.failed],
      [resultMissing, faultReason.grading],
    ] as const) {
      const faulty = await late(fields);
      expect([faulty.graded?.added?.points ?? null, faulty.record?.added]).toEqual([null, null]);
      expect(faulty.record?.reason).toContain(words);
    }
  });

  // Two pushes at one time: the grades order them by their grading times, and the record finds the
  // one the listing takes by its revision, whatever the record's steps.
  test.each([
    [null, 10],
    ["failed", null],
    // A push still grading has no grading time, so the listing puts it first, and the other ends.
    ["grading", 7],
  ] as [Fault | null, number | null][])(
    "of two pushes at one time, with %p at the later-graded one, both stores end the count at the push the grades take",
    async (fault, expected) => {
      const { points, added, record } = await bothWith(
        [
          { name: "standing", at: day.from - 6 * hour, points: 10, step: 1 },
          {
            name: "same-a",
            at: day.from + 9 * hour,
            points: 17,
            step: 3,
            grade: { graded_at: String(day.from + 10 * hour) },
          },
          {
            name: "same-b",
            at: day.from + 9 * hour,
            points: 20,
            step: 2,
            grade: { graded_at: String(day.from + 11 * hour) },
          },
        ],
        "same-b",
        fault
      );
      expect([points, added]).toEqual([expected, expected]);
      if (expected === null) namesFault(record, fault);
    }
  );

  test.each([
    [null, 5],
    ["failed", null],
    // With one push still grading, the window holds one graded push, which cannot start a change.
    ["grading", null],
  ] as [Fault | null, number | null][])(
    "two pushes at the window's only push time, with none before it and %p at the later-graded one, give a change from and through one time",
    async (fault, expected) => {
      const { points, added, record } = await bothWith(
        [
          {
            name: "same-a",
            at: day.from + 9 * hour,
            points: 12,
            grade: { graded_at: String(day.from + 10 * hour) },
          },
          {
            name: "same-b",
            at: day.from + 9 * hour,
            points: 17,
            grade: { graded_at: String(day.from + 11 * hour) },
          },
        ],
        "same-b",
        fault
      );
      expect([points, added]).toEqual([expected, expected]);
      if (expected !== null) {
        const at = new Date(day.from + 9 * hour).toISOString();
        expect([record?.from, record?.through, record?.covers_window]).toEqual([at, at, false]);
      } else if (fault === "failed") namesFault(record, fault);
      else expect(record?.reason).toContain("fewer than two graded pushes");
    }
  );

  test("a stored push that holds only a push mark ends the record's count, and the record never shows a mark", async () => {
    const stored = (
      marked: boolean
    ): { at: number; step: number; values: Record<string, number> }[] => [
      { at: day.from - 6 * hour, step: 1, values: { "checked.points": 10 } },
      { at: day.from + 2 * hour, step: 2, values: { "checked.points": 12 } },
      ...(marked
        ? [
            { at: day.from + 5 * hour, step: 3, values: { "sample.revision12": 0xabc } },
            { at: day.from + 9 * hour, step: 4, values: { "ci.not_graded": 1 } },
          ]
        : []),
    ];
    const serve = async (marked: boolean) => {
      using model = provedRouteModel();
      recordStored(model, {
        experiment: `${project}/experiment:${launch}`,
        recordExperiment: launch,
        readings: stored(marked),
        observedAt: observe,
      });
      const { status, item } = await served(model);
      expect(status).toBe(200);
      return item;
    };
    const marked = await serve(true);
    expect(marked?.proofs.points).toMatchObject({ end: null, added: null });
    expect(marked?.proofs.points.reason).toContain(
      `the window's newest reading of the record, at ${new Date(day.from + 9 * hour).toISOString()}, holds ci.not_graded`
    );
    const shown = JSON.stringify(marked?.record);
    expect(shown).not.toContain("ci.not_graded");
    expect(shown).not.toContain("sample.revision12");
    // Control: without the two marked pushes, the count ends at the graded one.
    expect((await serve(false))?.proofs.points.added).toBe(2);
  });

  describe("the record against the grade listing: baselines, measures, replicas and re-pushes", () => {
    type RedReading = { at: number; step: number; values: Record<string, number> };
    async function red3(
      reply: (params: Params) => Record<string, unknown>[],
      readings: RedReading[],
      options: {
        replica?: boolean;
        recordReadAt?: number;
        observedAt?: number;
      } = {}
    ) {
      using model = provedRouteModel();
      await publish(model.db, standIn(reply), "g", options.observedAt ?? observe);
      if (options.replica)
        model.db.run(
          "INSERT INTO coverage VALUES ('events.graded_runs', NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)"
        );
      recordStored(model, {
        experiment: `${project}/experiment:${launch}`,
        recordExperiment: launch,
        readings,
        observedAt: options.recordReadAt ?? observe,
      });
      const { status, item, body } = await served(model);
      expect([status, status === 200 ? "" : body.slice(0, 800)]).toEqual([200, ""]);
      const measures = item?.grades.measures ?? [];
      return {
        grades: measures.map((m) => ({
          measure: m.measure,
          points: m.added?.points ?? null,
          from: m.added?.from ?? null,
          through: m.added?.through ?? null,
          covers: m.added?.covers_window ?? null,
          reason: m.reason,
        })),
        gradedReason: item?.grades.reason ?? null,
        record: {
          added: item?.proofs.points.added ?? null,
          from: item?.proofs.points.from ?? null,
          through: item?.proofs.points.through ?? null,
          covers: item?.proofs.points.covers_window ?? null,
          reason: item?.proofs.points.reason ?? null,
        },
        perProof: item?.per_proof.points,
      };
    }
    const reading = (
      name: string,
      at: number,
      points: number,
      step: number,
      extra: Record<string, number> = {}
    ): RedReading => ({
      at,
      step,
      values: {
        "checked.points": points,
        "checked.built.functions": 100,
        "sample.revision12": revisionOf(name),
        ...extra,
      },
    });
    const row = (
      name: string,
      at: number,
      points: number,
      fields: Record<string, unknown> = {}
    ) => ({
      ...grade(commitOf(name), at, 100, points),
      ...fields,
    });
    const standingRow = row("standing", day.from - 6 * hour, 10);
    const firstRow = row("first-in", day.from + 2 * hour, 12);
    const lastRow = row("last-in", day.from + 9 * hour, 17);
    const threeReadings = [
      reading("standing", day.from - 6 * hour, 10, 1),
      reading("first-in", day.from + 2 * hour, 12, 2),
      reading("last-in", day.from + 9 * hour, 17, 3),
    ];

    test("both listings complete, the two agree", async () => {
      const got = await red3(listed([standingRow, firstRow, lastRow]), threeReadings);
      expect([got.grades[0]?.points, got.record.added]).toEqual([7, 7]);
    });

    test("the prior listing is refused; the window's listing is complete", async () => {
      const refusal = "The fixture denied access to the prior listing.";
      const got = await red3(
        (params) =>
          Number(params.until) <= day.from
            ? [coverage({ state: "refused", reason: refusal })]
            : listed([firstRow, lastRow])(params),
        threeReadings
      );
      expect(got.record.added).toEqual(got.grades[0]?.points ?? null);
      // Both start at the window's oldest graded push, and the record says why.
      expect([got.record.from, got.record.covers]).toEqual([got.grades[0]?.from ?? null, false]);
      expect(got.record.reason).toContain(
        "the grades of the seven days before the window are not read ("
      );
      expect(got.record.reason).toContain(
        "so the change starts at the window's oldest graded push"
      );
    });

    test("the prior listing's coverage starts two days before the window", async () => {
      const got = await red3(
        (params) =>
          Number(params.until) <= day.from
            ? [coverage({ covered_from: day.from - 48 * hour }), standingRow]
            : listed([firstRow, lastRow])(params),
        threeReadings
      );
      expect(got.record.added).toEqual(got.grades[0]?.points ?? null);
    });

    test("the prior listing belongs to an earlier run key of the experiment", async () => {
      const got = await red3(
        (params) =>
          Number(params.until) <= day.from
            ? [coverage({ run_key: "earlier-run" }), { ...standingRow, run_key: "earlier-run" }]
            : listed([firstRow, lastRow])(params),
        threeReadings
      );
      expect(got.record.added).toEqual(got.grades[0]?.points ?? null);
    });

    test("the window's listing is refused: the record counts its own readings and says it cannot check them", async () => {
      const got = await red3(
        (params) =>
          Number(params.until) <= day.from
            ? listed([standingRow])(params)
            : [coverage({ state: "refused", reason: "The fixture denied access to the window." })],
        threeReadings
      );
      expect(got.grades[0]?.points ?? null).toBeNull();
      expect([got.record.added, got.record.covers]).toEqual([7, true]);
      expect(got.record.reason).toContain("the CI grades do not name the window's pushes (");
    });

    // Two measures of one run: `another-measure` lists the rows `others` gives it.
    const twoMeasures =
      (others: Record<string, unknown>[], otherCoverage: Record<string, unknown> = {}) =>
      (params: Params) => {
        const rows: Record<string, unknown>[] = [
          coverage(),
          coverage({ measure: "another-measure", ...otherCoverage }),
          standingRow,
          firstRow,
          lastRow,
          ...others.map((r) => ({ ...r, measure: "another-measure" })),
        ];
        return rows.filter(
          (r) =>
            r.kind === "coverage" ||
            (Number(r.pushed_at) >= Number(params.since) &&
              Number(r.pushed_at) < Number(params.until))
        );
      };

    test("two measures whose listings name different pushes give the record no listing", async () => {
      // The control: the same pushes in both measures give the listing and its caveat.
      const same = await red3(twoMeasures([standingRow, firstRow, lastRow]), threeReadings);
      expect(same.record.added).toBe(7);
      expect(same.record.reason).toContain("the CI grades list 2 measures (");
      // another-measure has no grade of the last push, so its newest push is the first.
      const got = await red3(twoMeasures([standingRow, firstRow]), threeReadings);
      expect(got.record.reason).toContain("whose listings name different pushes");
      expect(got.record.reason).toContain("the CI grades do not name the window's pushes (");
    });

    test("two measures, one of whose window listings is refused, give the record no listing", async () => {
      const got = await red3(
        twoMeasures([], { state: "refused", reason: "The fixture denied access to the measure." }),
        threeReadings
      );
      expect(got.record.reason).toContain(
        "and the listing of another-measure cannot name the window's pushes ("
      );
      expect(got.record.reason).toContain("the CI grades do not name the window's pushes (");
    });

    test("the prior listing is refused, and the window's newest push's grade failed while its collector counted", async () => {
      const got = await red3(
        (params) =>
          Number(params.until) <= day.from
            ? [
                coverage({
                  state: "refused",
                  reason: "The fixture denied access to the prior listing.",
                }),
              ]
            : listed([firstRow, { ...lastRow, grade_failed: 1 }])(params),
        threeReadings
      );
      // Framework v105: where an endpoint push's grade does not stand, both are unknown.
      expect([got.grades[0]?.points ?? null, got.record.added]).toEqual([null, null]);
    });

    test("the prior listing is refused, and the window's newest push is still grading (no reading)", async () => {
      const got = await red3(
        (params) =>
          Number(params.until) <= day.from
            ? [
                coverage({
                  state: "refused",
                  reason: "The fixture denied access to the prior listing.",
                }),
              ]
            : listed([firstRow, { ...lastRow, ...resultMissing }])(params),
        threeReadings.slice(0, 2)
      );
      expect([got.grades[0]?.points ?? null, got.record.added]).toEqual([null, null]);
    });

    test("two measures, and the window's newest push's grade failed in both", async () => {
      const other = (r: Record<string, unknown>): Record<string, unknown> => ({
        ...r,
        measure: "another-measure",
      });
      const failedLast = { ...lastRow, grade_failed: 1 };
      const got = await red3(
        (params) =>
          [
            coverage(),
            coverage({ measure: "another-measure" }),
            standingRow,
            firstRow,
            failedLast,
            other(standingRow),
            other(firstRow),
            other(failedLast),
          ].filter(
            (r) =>
              r.kind === "coverage" ||
              (Number(r.pushed_at) >= Number(params.since) &&
                Number(r.pushed_at) < Number(params.until))
          ),
        threeReadings
      );
      expect([got.grades.map((m) => m.points), got.record.added]).toEqual([[null, null], null]);
    });

    test("replica unchecked, the listing holds every push", async () => {
      const got = await red3(listed([standingRow, firstRow, lastRow]), threeReadings, {
        replica: true,
      });
      expect([got.grades[0]?.points, got.record.added]).toEqual([7, 7]);
    });

    test("replica unchecked, the listing lacks the window's newest push the record holds", async () => {
      const got = await red3(listed([standingRow, firstRow]), threeReadings, { replica: true });
      // The record holds a graded reading at +9h; a known count from a listing that may be
      // incomplete should either use it or say that it may miss it.
      expect(got.record.added === 7 || got.record.reason !== null).toBe(true);
    });

    test("replica checked, the complete listing lacks the window's newest push the record holds", async () => {
      const got = await red3(listed([standingRow, firstRow]), threeReadings);
      expect(got.record.added === 7 || got.record.reason !== null).toBe(true);
    });

    // One commit pushed twice in the window (a force push back to it): each push has its own run.
    const againRow = (
      name: string,
      at: number,
      points: number,
      fields: Record<string, unknown> = {}
    ) => row(name, at, points, { run_id: String(runOf(`${name}-again`)), ...fields });

    test("the window's oldest graded push's commit is pushed again later in the window", async () => {
      const got = await red3(
        listed([
          row("a", day.from + 1 * hour, 5),
          row("b", day.from + 2 * hour, 9),
          againRow("a", day.from + 5 * hour, 5),
          row("c", day.from + 9 * hour, 12),
        ]),
        [
          reading("a", day.from + 1 * hour, 5, 1),
          reading("b", day.from + 2 * hour, 9, 2),
          reading("a", day.from + 5 * hour, 5, 3),
          reading("c", day.from + 9 * hour, 12, 4),
        ]
      );
      expect([got.record.from, got.record.through]).toEqual([
        got.grades[0]?.from ?? null,
        got.grades[0]?.through ?? null,
      ]);
    });

    test("as Q1, and CI did not grade the second push (collector missing)", async () => {
      const got = await red3(
        listed([
          row("a", day.from + 1 * hour, 5),
          row("b", day.from + 2 * hour, 9),
          againRow("a", day.from + 5 * hour, 5, {
            evidence: { build: "ok", collector: "missing" },
          }),
          row("c", day.from + 9 * hour, 12),
        ]),
        [
          reading("a", day.from + 1 * hour, 5, 1),
          reading("b", day.from + 2 * hour, 9, 2),
          {
            at: day.from + 5 * hour,
            step: 3,
            values: {
              "checked.built.functions": 100,
              "ci.not_graded": 1,
              "sample.revision12": revisionOf("a"),
            },
          },
          reading("c", day.from + 9 * hour, 12, 4),
        ]
      );
      expect(got.record.added).toEqual(got.grades[0]?.points ?? null);
    });

    test("the window's newest push re-pushes an earlier commit, graded after the record's last read", async () => {
      const got = await red3(
        listed([
          standingRow,
          row("a", day.from + 2 * hour, 12),
          row("b", day.from + 4 * hour, 15),
          againRow("a", day.to - hour, 12, {
            graded_at: String(day.to + 3 * hour),
            loaded_at: String(day.to + 3.5 * hour),
          }),
        ]).bind(null),
        [
          reading("standing", day.from - 6 * hour, 10, 1),
          reading("a", day.from + 2 * hour, 12, 2),
          reading("b", day.from + 4 * hour, 15, 3),
        ],
        { recordReadAt: day.to + 2 * hour, observedAt: day.to + 4 * hour }
      );
      // The push the grades end at is not in the record: unknown, as in Q3c, or the same push.
      expect(got.record.added === null || got.record.through === got.grades[0]?.through).toBe(true);
    });

    test("the newest push is a new commit graded after the record's last read", async () => {
      const got = await red3(
        listed([
          standingRow,
          row("a", day.from + 2 * hour, 12),
          row("b", day.from + 4 * hour, 15),
          row("d", day.to - hour, 12, {
            graded_at: String(day.to + 3 * hour),
            loaded_at: String(day.to + 3.5 * hour),
          }),
        ]),
        [
          reading("standing", day.from - 6 * hour, 10, 1),
          reading("a", day.from + 2 * hour, 12, 2),
          reading("b", day.from + 4 * hour, 15, 3),
        ],
        { recordReadAt: day.to + 2 * hour, observedAt: day.to + 4 * hour }
      );
      expect(got.record.added).toBeNull();
    });

    test("two measures of one run give two changes at the pushes of the record's one count, which says so", async () => {
      const other = (r: Record<string, unknown>, points: number): Record<string, unknown> => ({
        ...r,
        measure: "another-measure",
        checked: { ...(r.checked as object), points },
      });
      const got = await red3(
        (params) => [
          coverage(),
          coverage({ measure: "another-measure" }),
          ...[standingRow, firstRow, lastRow].filter(
            (r) =>
              Number(r.pushed_at) >= Number(params.since) &&
              Number(r.pushed_at) < Number(params.until)
          ),
          ...[other(standingRow, 1), other(firstRow, 2), other(lastRow, 4)].filter(
            (r) =>
              Number(r.pushed_at) >= Number(params.since) &&
              Number(r.pushed_at) < Number(params.until)
          ),
        ],
        threeReadings
      );
      // One count against two measures: the pushes are the same, and the reason says it can match only one.
      expect(got.grades.map(({ from, through }) => [from, through])).toEqual(
        got.grades.map(() => [got.record.from, got.record.through])
      );
      expect(got.record.reason).toContain("the record holds one count");
    });
  });

  describe("the record against a listing the grade read flags", () => {
    async function listedRecordedWith(
      pushes: Listed[],
      extra: { at: number; step: number; values: Record<string, number> }[],
      replicaUnavailable: boolean
    ) {
      using model = provedRouteModel();
      await publish(
        model.db,
        standIn(
          listed(
            pushes.map(({ name, at, points, grade: fields }) => ({
              ...grade(commitOf(name), at, 100, points),
              ...fields,
            }))
          )
        ),
        "g",
        observe
      );
      recordStored(model, {
        experiment: `${project}/experiment:${launch}`,
        recordExperiment: launch,
        readings: [
          ...pushes.flatMap(({ name, at, points, reading, step }, index) =>
            reading === null
              ? []
              : [
                  {
                    at,
                    step: step ?? index + 1,
                    values: reading ?? {
                      "checked.points": points,
                      "checked.built.functions": 100,
                      "sample.revision12": revisionOf(name),
                    },
                  },
                ]
          ),
          ...extra,
        ],
        observedAt: observe,
      });
      if (replicaUnavailable)
        model.db.run(
          "INSERT INTO coverage VALUES ('events.graded_runs', NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)"
        );
      const { status, item, body } = await served(model);
      expect([status, status === 200 ? "" : body.slice(0, 500)]).toEqual([200, ""]);
      return item;
    }
    const flaggedPushes: Listed[] = [
      { name: "standing", at: day.from - 6 * hour, points: 10 },
      { name: "first-in", at: day.from + 2 * hour, points: 12 },
      { name: "last-in", at: day.from + 9 * hour, points: 17 },
    ];
    const newerReading = [
      {
        at: day.from + 11 * hour,
        step: 4,
        values: {
          "checked.points": 25,
          "checked.built.functions": 100,
          "sample.revision12": revisionOf("newer-than-listing"),
        },
      },
    ];

    test.each([false, true])(
      "a record reading newer than the listing's newest push is named beside the count (replica unavailable: %p)",
      async (replica) => {
        const item = await listedRecordedWith(flaggedPushes, newerReading, replica);
        const grades = item?.grades.measures[0]?.added;
        const count = item?.proofs.points;
        expect([count?.added, count?.through]).toEqual([
          grades?.points ?? null,
          grades?.through ?? null,
        ]);
        expect(count?.reason ?? "").toContain("the record holds a reading of a newer push");
        if (replica) expect(count?.reason ?? "").toContain("may be incomplete");
      }
    );
    test("a listing the replica cannot vouch for gives the record's count that caveat", async () => {
      const item = await listedRecordedWith(flaggedPushes, [], true);
      expect(item?.proofs.points.added).toBe(item?.grades.measures[0]?.added?.points ?? null);
      expect(item?.proofs.points.reason ?? "").toContain("may be incomplete");
      const complete = await listedRecordedWith(flaggedPushes, [], false);
      expect(complete?.proofs.points.reason).toBeNull();
    });

    // The same commit pushed twice in the window: oldest graded push X, then Y, then X again, then Z.
    test.each([
      ["same points for both X grades", 12, 12],
      ["X graded differently the second time", 12, 14],
    ] as [string, number, number][])(
      "a commit pushed twice is two pushes (%s)",
      async (_, firstX, secondX) => {
        const pushes: Listed[] = [
          { name: "X", at: day.from + 2 * hour, points: firstX },
          { name: "Y", at: day.from + 4 * hour, points: 13 },
          { name: "X", at: day.from + 6 * hour, points: secondX, grade: { run_id: "777001" } },
          { name: "Z", at: day.from + 9 * hour, points: 17 },
        ];
        const item = await listedRecordedWith(pushes, [], false);
        const g = item?.grades.measures[0]?.added;
        const r = item?.proofs.points;
        expect([r?.added, r?.from]).toEqual([g?.points ?? null, g?.from ?? null]);
      }
    );
  });

  test("passes each grade reason the projection sends through verbatim", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(
        listed([
          grade("last-before", day.from - hour, 10, 1),
          { ...grade("first-in", day.from + hour, 20, 2), reason: " grading_failed " },
          {
            ...grade("last-in", day.from + 2 * hour, 29, 4),
            reason: " collector_late ",
            evidence: { build: "ok", collector: "partial" },
          },
        ])
      )
    );
    const response = await answer(model);
    expect(response.status).toBe(200);
    const [measure] = response.grades?.measures ?? [];
    expect(measure?.runs?.map(({ reason }) => reason)).toEqual([
      " grading_failed ",
      " collector_late ",
    ]);
    // The last push's own reason stands beside why its points are unknown.
    expect(measure?.reason).toContain(" collector_late ");
  });

  test("passes a coverage listing's reason through verbatim", async () => {
    using model = provedRouteModel();
    const paused = " paused by the collector ";
    await publish(
      model.db,
      standIn(() => [coverage({ state: "partial", reason: paused })])
    );
    const response = await answer(model);
    expect(response.status).toBe(200);
    const [measure] = response.grades?.measures ?? [];
    expect(measure?.coverage.map(({ reason }) => reason)).toEqual([paused]);
    expect(measure?.reason).toBe(paused);
  });

  test("words its own reason for a coverage listing whose reason is blank", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(() => [coverage({ state: "partial", reason: "  " })])
    );
    const response = await answer(model);
    expect(response.status).toBe(200);
    const [measure] = response.grades?.measures ?? [];
    expect(measure?.coverage.map(({ reason }) => reason)).toEqual([null]);
    expect(measure?.reason).toBe("a scoped grade listing does not cover the window");
  });

  test("returns separate grade changes for two measures of the same run and commits", async () => {
    using model = provedRouteModel();
    const fixtures = [
      grade("before", day.from - hour, 8, 3),
      grade("first", day.from + hour, 11, 5),
      { ...grade("last", day.from + 2 * hour, 9, 6), run_attempt: 2 },
      { ...grade("safety-before", day.from - 2 * hour, 14, 9), measure: "safety" },
      { ...grade("first", day.from + hour, 11, 5), measure: "safety" },
      { ...grade("last", day.from + 2 * hour, 12, 2), measure: "safety" },
    ];
    const measured = (rows: typeof fixtures) =>
      standIn((params) => [coverage({ measure: "safety" }), ...listed(rows)(params)]);
    await publish(model.db, measured(fixtures.toReversed()));
    const result = await answer(model);
    expect(result.status).toBe(200);
    expect(result.grades).toMatchObject({
      measures: [
        {
          measure: "boot",
          before: { run_id: runOf("before"), build_functions: 8, points: 3 },
          runs: [
            { commit: "first", repository_id: 4001, branch: "topic" },
            {
              commit: "last",
              run_id: runOf("last"),
              run_attempt: 2,
              build_functions: 9,
              totals: { functions: 9000, points: 90 },
            },
          ],
          added: {
            from: "2026-12-25T23:00:00.000Z",
            through: "2026-12-26T02:00:00.000Z",
            build_functions: 1,
            points: 3,
            covers_window: true,
          },
          reason: null,
        },
        {
          measure: "safety",
          before: { run_id: runOf("safety-before"), build_functions: 14, points: 9 },
          runs: [{ commit: "first" }, { commit: "last" }],
          added: {
            from: "2026-12-25T22:00:00.000Z",
            through: "2026-12-26T02:00:00.000Z",
            build_functions: -2,
            points: -7,
            covers_window: true,
          },
          reason: null,
        },
      ],
    });
    expect(result.source?.reason).toBeNull();
    await publish(model.db, measured(fixtures), "g2", observe + hour);
    const ordered = await answer(model);
    expect(ordered.grades?.measures).toEqual(result.grades?.measures);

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
    const partial = await answer(model);
    expect(partial.grades?.measures).toMatchObject([
      {
        measure: "boot",
        before: { run_id: runOf("before") },
        added: { build_functions: 1, points: 3, covers_window: true },
        reason: null,
      },
      {
        measure: "safety",
        before: null,
        added: { build_functions: 1, points: -3, covers_window: false },
        reason: expect.stringContaining(refusal),
      },
    ]);
  });

  const pushed = day.from + hour;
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
  const twoRows =
    "the scoped grade read gives 2 different rows for this run, and it sends one current row for each run";
  const newestUncounted = "The newest push in this window supplies no counts";

  // The scoped read sends each run's current row alone. A superseded row beside it breaks that, and
  // the push reads unknown, since a row chosen here could be an earlier score.
  test.each([
    {
      name: "a failure then a success",
      superseded: { ...grade("pushed", pushed, 99, 9), grade_failed: 1 },
      current: retried(grade("pushed", pushed, 11, 5)),
      counts: { build_functions: 11, points: 5 },
      added: { build_functions: 3, points: 2 },
    },
    {
      name: "a changed retry",
      superseded: grade("pushed", pushed, 10, 4),
      current: retried(grade("pushed", pushed, 9, 6)),
      counts: { build_functions: 9, points: 6 },
      added: { build_functions: 1, points: 3 },
    },
    {
      name: "an unchanged retry",
      superseded: grade("pushed", pushed, 11, 5),
      current: retried(grade("pushed", pushed, 11, 5)),
      counts: { build_functions: 11, points: 5 },
      added: { build_functions: 3, points: 2 },
    },
    {
      name: "a late old delivery",
      superseded: { ...grade("pushed", pushed, 10, 4), loaded_at: String(pushed + 20 * hour) },
      current: retried(grade("pushed", pushed, 9, 6)),
      counts: { build_functions: 9, points: 6 },
      added: { build_functions: 1, points: 3 },
    },
  ])(
    "reads the current row after $name, and no count when the superseded row comes too",
    async ({ superseded, current, counts, added }) => {
      using model = provedRouteModel();
      const prior = grade("before", day.from - hour, 8, 3);
      await publish(model.db, standIn(listed([prior, current])));
      const alone = await answer(model);
      expect(alone.status).toBe(200);
      expect(alone.grades).toEqual({
        measures: [
          expect.objectContaining({
            before: expect.objectContaining({ commit: "before", build_functions: 8, points: 3 }),
            runs: [expect.objectContaining({ run_attempt: 2, ...counts, reason: null })],
            added: {
              ...added,
              from: "2026-12-25T23:00:00.000Z",
              through: "2026-12-26T01:00:00.000Z",
              covers_window: true,
            },
            reason: null,
          }),
        ],
        reason: null,
      });
      await publish(model.db, standIn(listed([prior, superseded, current])), "g2", observe + hour);
      const both = await answer(model);
      expect(both.status).toBe(200);
      expect(both.grades).toEqual({
        measures: [
          expect.objectContaining({
            before: expect.objectContaining({ commit: "before", build_functions: 8, points: 3 }),
            runs: [
              expect.objectContaining({
                run_attempt: 1,
                build_functions: null,
                points: null,
                reason: twoRows,
              }),
              expect.objectContaining({
                run_attempt: 2,
                build_functions: null,
                points: null,
                reason: twoRows,
              }),
            ],
            added: null,
            reason: `${newestUncounted}. ${twoRows}`,
          }),
        ],
        reason: null,
      });
    }
  );

  const expired = "The saved result expired and no unchanged copy was kept.";
  const unusable = "The new grading job saved a result with no usable counts.";
  const unproved = "The fixture's grading attempt could not be verified.";
  const noAttempt = "the scoped grade read does not say which grading attempt saved this result";
  const baseline = { commit: "before", build_functions: 8, points: 3 };
  interface AttemptCase {
    name: string;
    prior?: Record<string, unknown>[];
    rows: Record<string, unknown>[];
    before?: null;
    runs: Record<string, unknown>[];
    added: { build_functions: number | null; points: number | null; covers_window: boolean } | null;
    reason?: string;
  }
  test.each<AttemptCase>([
    {
      name: "expiry with the copy",
      rows: [
        grade("first", pushed, 10, 4),
        grade("second", pushed + 2 * hour, 12, 7),
        { ...grade("second", pushed + 2 * hour, 12, 7), loaded_at: String(pushed + 30 * hour) },
      ],
      runs: [
        { commit: "first", build_functions: 10, points: 4, reason: null },
        {
          commit: "second",
          loaded_at: new Date(pushed + 4 * hour).toISOString(),
          build_functions: 12,
          points: 7,
          reason: null,
        },
      ],
      added: { build_functions: 4, points: 4, covers_window: true },
    },
    {
      name: "expiry without the copy",
      rows: [
        grade("first", pushed, 10, 4),
        unknownResult(grade("second", pushed + 2 * hour, 12, 7), expired),
      ],
      runs: [
        { commit: "first", build_functions: 10, points: 4, reason: null },
        { commit: "second", build_functions: null, points: null, reason: expired },
      ],
      added: null,
      reason: `${newestUncounted}. ${expired}`,
    },
    {
      name: "one commit pushed twice to one branch, as two workflow runs",
      rows: [
        { ...grade("twice", pushed, 10, 4), run_id: String(runOf("twice-first-run")) },
        { ...grade("twice", pushed + 2 * hour, 12, 5), run_id: String(runOf("twice-second-run")) },
      ],
      runs: [
        { run_id: runOf("twice-first-run"), run_attempt: 1, build_functions: 10, points: 4 },
        { run_id: runOf("twice-second-run"), run_attempt: 1, build_functions: 12, points: 5 },
      ],
      added: { build_functions: 4, points: 2, covers_window: true },
    },
    {
      // A push is told apart by source, branch, commit and run, so rows on two branches stay two
      // pushes even where they name one run number.
      name: "the same commit on two branches",
      rows: [
        grade("shared", pushed, 10, 4),
        { ...grade("shared", pushed + 2 * hour, 12, 5), branch: "other" },
      ],
      runs: [
        { branch: "topic", run_id: runOf("shared"), build_functions: 10, points: 4, reason: null },
        { branch: "other", run_id: runOf("shared"), build_functions: 12, points: 5, reason: null },
      ],
      added: { build_functions: 4, points: 2, covers_window: true },
    },
    {
      name: "a publication-only rerun, which saves attempt 1's result again",
      rows: [
        grade("pushed", pushed, 11, 5),
        { ...grade("pushed", pushed, 11, 5), loaded_at: String(pushed + 30 * hour) },
      ],
      runs: [
        {
          run_attempt: 1,
          loaded_at: new Date(pushed + 2 * hour).toISOString(),
          build_functions: 11,
          points: 5,
          reason: null,
        },
      ],
      added: { build_functions: 3, points: 2, covers_window: true },
    },
    {
      name: "a new grading job whose result is unusable",
      rows: [retried(unknownResult(grade("pushed", pushed, 13, 6), unusable))],
      runs: [{ run_attempt: 2, build_functions: null, points: null, reason: unusable }],
      added: null,
      reason: `${newestUncounted}. ${unusable}`,
    },
    ...["result_missing", "grading_failed"].map((reason) => ({
      name: `the projection's unknown row for a new grading job: ${reason}`,
      rows: [
        retried(unknownResult(grade("pushed", pushed, 0, 0), reason), {
          graded_at: null,
          totals: {},
        }),
      ],
      runs: [{ run_attempt: 2, build_functions: null, points: null, reason }],
      added: null,
      reason: `${newestUncounted}. ${reason}`,
    })),
    {
      name: "two different rows of one run",
      rows: [
        grade("pushed", pushed, 11, 5),
        { ...grade("pushed", pushed, 12, 5), loaded_at: String(pushed + 3 * hour) },
      ],
      runs: [
        { run_attempt: 1, build_functions: null, points: null, reason: twoRows },
        { run_attempt: 1, build_functions: null, points: null, reason: twoRows },
      ],
      added: null,
      reason: `${newestUncounted}. ${twoRows}`,
    },
    {
      name: "a result that names no grading attempt",
      rows: [{ ...grade("pushed", pushed, 11, 5), run_attempt: null }],
      runs: [{ run_attempt: null, build_functions: null, points: null, reason: noAttempt }],
      added: null,
      reason: `${newestUncounted}. ${noAttempt}`,
    },
    {
      name: "a row whose grading attempt is unproved, with the projection's reason",
      rows: [
        { ...unknownResult(grade("pushed", pushed, 0, 0), "grading_failed"), run_attempt: null },
      ],
      runs: [{ run_attempt: null, build_functions: null, points: null, reason: "grading_failed" }],
      added: null,
      reason: `${newestUncounted}. grading_failed`,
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
        { run_attempt: 1, build_functions: null, points: null, reason: twoRows },
        { run_attempt: null, build_functions: null, points: null, reason: unproved },
      ],
      added: null,
      reason: `${newestUncounted}. ${unproved}`,
    },
    {
      name: "two outputs for the current grading attempt",
      rows: [{ ...grade("pushed", pushed, 11, 5), result_count: 2 }],
      runs: [
        {
          run_attempt: 1,
          build_functions: null,
          points: null,
          reason: "the scoped grade read counts 2 outputs for this grading attempt",
        },
      ],
      added: null,
      reason: `${newestUncounted}. the scoped grade read counts 2 outputs for this grading attempt`,
    },
    {
      name: "a grading attempt whose outputs the projection could not count",
      rows: [{ ...grade("pushed", pushed, 11, 5), result_count: null }],
      runs: [
        {
          run_attempt: 1,
          build_functions: null,
          points: null,
          reason: "the scoped grade read does not count the outputs of this grading attempt",
        },
      ],
      added: null,
      reason: `${newestUncounted}. the scoped grade read does not count the outputs of this grading attempt`,
    },
    {
      name: "a baseline whose newest push has no result, after an older graded push",
      prior: [
        grade("older", day.from - 3 * hour, 8, 3),
        unknownResult(grade("before", day.from - hour, 0, 0), "result_missing"),
      ],
      rows: [grade("first", pushed, 11, 5), grade("last", pushed + 2 * hour, 13, 6)],
      before: null,
      runs: [
        { commit: "first", build_functions: 11, points: 5, reason: null },
        { commit: "last", build_functions: 13, points: 6, reason: null },
      ],
      added: null,
      reason: "The newest push in the 7 days before the window supplies no counts. result_missing",
    },
    {
      name: "no push in the seven days before the window",
      prior: [],
      rows: [grade("first", pushed, 11, 5), grade("last", pushed + 2 * hour, 13, 6)],
      before: null,
      runs: [
        { commit: "first", build_functions: 11, points: 5, reason: null },
        { commit: "last", build_functions: 13, points: 6, reason: null },
      ],
      added: { build_functions: 2, points: 1, covers_window: false },
      reason: "The prior listing gives no push for this measure",
    },
    {
      name: "no push before the window, and a failed grade as the window's oldest",
      prior: [],
      rows: [
        { ...grade("first", pushed, 11, 5), grade_failed: 1 },
        grade("middle", pushed + hour, 12, 6),
        grade("last", pushed + 2 * hour, 13, 6),
      ],
      before: null,
      runs: [
        { commit: "first", build_functions: null, points: null, reason: "the grade failed" },
        { commit: "middle", build_functions: 12, points: 6, reason: null },
        { commit: "last", build_functions: 13, points: 6, reason: null },
      ],
      added: null,
      reason:
        "The prior listing gives no push for this measure. The oldest graded push in this window supplies no counts. the grade failed",
    },
  ])("reads each push's current grading attempt alone: $name", async (fixture) => {
    using model = provedRouteModel();
    const prior = fixture.prior ?? [grade("before", day.from - hour, 8, 3)];
    await publish(model.db, standIn(listed([...prior, ...fixture.rows])));
    const { status, grades } = await answer(model);
    expect(status).toBe(200);
    expect(grades?.measures).toHaveLength(1);
    const [measure] = grades?.measures ?? [];
    expect(measure?.before ?? null).toEqual(
      fixture.before === null ? null : expect.objectContaining(baseline)
    );
    expect(measure?.runs).toEqual(fixture.runs.map((run) => expect.objectContaining(run)));
    expect(measure?.added ?? null).toEqual(
      fixture.added === null ? null : expect.objectContaining(fixture.added)
    );
    expect(measure?.reason ?? null).toBe(fixture.reason ?? null);
    expect(grades?.reason).toBeNull();
  });

  test("keeps the reason for a refused baseline when the window gives a partial change", async () => {
    using model = provedRouteModel();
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
    const result = await answer(model);
    expect(result.status).toBe(200);
    expect(result.grades).toMatchObject({
      reason: null,
      measures: [
        {
          measure: "boot",
          before: null,
          added: { build_functions: -2, points: 5, covers_window: false },
          reason: expect.stringContaining(refusal),
        },
      ],
    });
    expect(result.source?.reason).toBeNull();
  });

  test("retains both the empty-window fact and the provider's baseline refusal", async () => {
    using model = provedRouteModel();
    const refusal = "The prior grade listing is restricted to its provider.";
    await publish(
      model.db,
      standIn((params) =>
        Number(params.until) <= day.from
          ? [coverage({ state: "refused", reason: refusal })]
          : [coverage()]
      )
    );
    const response = await answer(model);
    expect(response.grades?.measures).toMatchObject([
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
    using model = provedRouteModel();
    await publish(model.db, standIn(listed([grade("before", day.from - hour, 9, 2)])));
    const withBaseline = (await answer(model)).grades?.measures?.[0];
    expect(withBaseline).toMatchObject({
      before: { commit: "before" },
      runs: [],
      added: null,
    });
    await publish(model.db, standIn(listed([])), "g2", observe + hour);
    const empty = (await answer(model)).grades;
    const withoutBaseline = empty?.measures?.[0];
    expect(withoutBaseline).toMatchObject({
      before: null,
      runs: [],
      added: null,
    });
    expect(typeof withBaseline?.reason).toBe("string");
    expect(withoutBaseline?.reason).toContain(withBaseline?.reason ?? "");
    expect(withoutBaseline?.reason).not.toBe(withBaseline?.reason);
    expect(empty?.reason).toBeNull();
  });

  test("preserves a measure baseline when the window listing does not authorize its runs", async () => {
    using model = provedRouteModel();
    const reason = "The current measure listing has not completed.";
    await publish(
      model.db,
      standIn((params) =>
        Number(params.until) <= day.from
          ? [coverage(), grade("before", day.from - hour, 9, 2)]
          : [coverage({ state: "partial", reason }), grade("inside", day.from + hour, 12, 3)]
      )
    );
    const response = await answer(model);
    expect(response.grades?.measures).toMatchObject([
      { measure: "boot", before: { commit: "before" }, runs: null, added: null, reason },
    ]);
  });

  test.each([
    { fixture: "no window push", pushAtEnd: false },
    { fixture: "only a push at the exclusive end", pushAtEnd: true },
  ])("keeps a measure with a covered baseline and $fixture", async ({ pushAtEnd }) => {
    using model = provedRouteModel();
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
    const response = await answer(model, {
      from: window.from,
      to: new Date(end).toISOString(),
    });
    expect(response.status).toBe(200);
    expect(response.grades?.measures).toMatchObject([
      {
        measure: "boot",
        runs: [{ commit: "primary-inside" }],
        added: { build_functions: 4, points: 1, covers_window: true },
        reason: null,
      },
      {
        measure: "second",
        coverage: [],
        before: { commit: "second-before", build_functions: 26, points: 13 },
        runs: null,
        added: null,
      },
    ]);
    expect(response.grades?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual([
      "primary-inside",
    ]);
    expect(response.grades?.measures?.[1]?.reason?.trim()).toBeTruthy();
  });

  test("keeps the known run's measures when the window listing has no rows", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model);
    expect(response.status).toBe(200);
    expect(response.grades?.measures).toMatchObject([
      {
        measure: "boot",
        before: { commit: "primary-before", build_functions: 5, points: 3 },
        coverage: [],
        runs: null,
        added: null,
      },
      {
        measure: "second",
        before: { commit: "second-before", build_functions: 26, points: 13 },
        coverage: [],
        runs: null,
        added: null,
      },
    ]);
    for (const measure of response.grades?.measures ?? []) {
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
      using model = provedRouteModel();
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
      const wide = await answer(model);
      const reply = await answer(model, { from, to });
      expect(wide.status).toBe(200);
      expect(wide.grades?.measures).toEqual([]);
      const conflict = wide.grades?.reason;
      expect(conflict).toContain("the experiment's saved mapping names more than one run");
      expect(reply.status).toBe(200);
      expect(reply.source).toMatchObject({ published_at: null, version: null });
      if (measure === null) {
        expect(reply.grades?.measures).toEqual([]);
        expect(reply.grades?.reason).toBe(conflict);
        expect(reply.source?.reason).toBe(conflict);
      } else {
        expect(reply.grades?.measures).toMatchObject([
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
    using model = provedRouteModel(end);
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
    const fractional = await answer(model, {
      from: "2027-01-02T01:59:59.999999999Z",
      to: "2027-01-03T02:00:00Z",
    });
    const touching = await answer(model, {
      from: "2027-01-02T02:00:00Z",
      to: "2027-01-03T02:00:00Z",
    });
    expect([fractional.status, touching.status]).toEqual([200, 200]);
    expect(fractional.grades?.measures).toMatchObject([
      {
        measure: "boot",
        before: null,
        runs: [
          { commit: "first", build_functions: 53, points: 31 },
          { commit: "last", build_functions: 41, points: 29 },
        ],
        added: { build_functions: -12, points: -2, covers_window: false },
      },
    ]);
    expect(fractional.grades?.measures?.[0]?.reason?.trim()).toBeTruthy();
    expect(fractional.source?.reason).toBeNull();
    expect(touching.grades?.measures).toMatchObject([
      {
        measure: "boot",
        before: { commit: "baseline", build_functions: 80, points: 30 },
        runs: [
          { commit: "first", build_functions: 53, points: 31 },
          { commit: "last", build_functions: 41, points: 29 },
        ],
        added: { build_functions: -39, points: -1, covers_window: true },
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
      using model = provedRouteModel();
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
      const reply = await answer(model, {
        from: "2026-12-26T04:00:00Z",
        to: "2026-12-27T00:00:00Z",
      });
      expect(reply.status).toBe(200);
      if (expectedMeasures === undefined) {
        expect(reply.grades?.measures).toEqual([]);
        expect(reply.grades?.reason).toBe(reply.source?.reason);
      } else {
        expect(reply.grades?.measures).toMatchObject(expectedMeasures);
      }
      expect(reply.source?.reason?.trim()).toBeTruthy();
      expect(reply.source?.observed_at).toBeNull();
    }
  );

  test("keeps the repeated key and its roster within the selected project and experiment", async () => {
    using model = provedRouteModel();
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
      [project, "exp-b"],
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
    const reply = await answer(model, {
      from: window.from,
      to: "2026-12-26T02:00:00.001Z",
    });
    expect(reply.status).toBe(200);
    expect(reply.grades?.measures).toMatchObject([
      {
        measure: "boot",
        before: null,
        runs: [
          { commit: "first-in-window", build_functions: 7, points: 2 },
          { commit: "across-split", build_functions: 9, points: 4 },
        ],
        added: { build_functions: 2, points: 2, covers_window: false },
      },
    ]);
    expect(reply.grades?.measures?.[0]?.reason?.trim()).toBeTruthy();
    expect(reply.source?.reason).toBeNull();
  });

  test("keeps separate prior and current listing refusals in the single-measure answer", async () => {
    using model = provedRouteModel();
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
    const { grades } = await answer(model);
    expect(grades?.measures?.[0]?.reason).toContain(priorReason);
    expect(grades?.measures?.[0]?.reason).toContain(currentReason);
    expect(grades?.reason).toBeNull();
  });

  test("takes a partial change only from the current run when the baseline belongs to another", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model);
    const fractional = await answer(model, {
      ...window,
      from: "2026-12-26T00:00:00.000000001Z",
    });
    expect([response.status, fractional.status]).toEqual([200, 200]);
    // toMatchObject below writes its asymmetric matchers into the received objects.
    const [whole, trimmed] = [response, fractional].map(
      ({ grades }) => grades?.measures?.[0]?.reason
    );
    expect(whole).toContain("the prior listing belongs to another run of the experiment");
    expect(trimmed).toEqual(expect.any(String));
    expect(trimmed).not.toBe(whole);
    for (const current of [response, fractional]) {
      expect(current.grades?.measures).toMatchObject([
        {
          measure: "boot",
          before: null,
          runs: [
            { commit: "first", build_functions: 7, points: 5 },
            { commit: "last", build_functions: 9, points: 4 },
          ],
          added: { build_functions: 2, points: -1, covers_window: false },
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
      change: { build_functions: null, points: 3 },
    },
    {
      providerReason: "The fixture lost the collector result.",
      evidence: { build: "ok", collector: "missing" },
      change: { build_functions: 2, points: null },
    },
    {
      // An endpoint that supplies no counts gives no difference, not one of two null counts.
      providerReason: "The fixture lost both the build and the collector results.",
      evidence: { build: "missing", collector: "missing" },
      change: null,
    },
  ])(
    "keeps each available change when the endpoint has incomplete evidence: $providerReason",
    async ({ providerReason, evidence, change }) => {
      using model = provedRouteModel();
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
      const response = await answer(model);
      expect(response.grades?.measures).toMatchObject([
        {
          measure: "boot",
          before: { run_id: runOf("before") },
          runs: [{ run_id: runOf("inside"), commit: null, repository_id: null, repo: null }],
          added: change && { ...change, covers_window: true },
        },
      ]);
      expect(response.grades?.measures?.[0]?.reason?.split(providerReason)).toHaveLength(2);
    }
  );

  test("keeps a shared provider explanation once across missing counts at different endpoints", async () => {
    using model = provedRouteModel();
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
    const { grades } = await answer(model);
    const measure = grades?.measures?.[0];
    expect(measure?.added).toMatchObject({
      build_functions: null,
      points: null,
      covers_window: true,
    });
    expect(measure?.reason?.split(providerReason)).toHaveLength(2);
  });

  test("requires coverage only from the first stored point up to the exclusive point", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model, {
      from: "2026-12-26T00:00:00.999999999Z",
      to: "2026-12-26T00:00:01.001000001Z",
    });
    expect(response.grades?.measures).toMatchObject([
      {
        measure: "boot",
        coverage: [
          {
            covered_from: "2026-12-26T00:00:01.000Z",
            covered_until: "2026-12-26T00:00:01.002Z",
          },
        ],
        runs: [{ commit: "first-covered-point" }],
      },
      { measure: "empty-outside-window", coverage: [], runs: null, added: null },
      { measure: "second", coverage: [], runs: null, added: null },
    ]);
    expect(response.grades?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual([
      "first-covered-point",
    ]);
    expect(response.grades?.measures?.[1]?.reason?.trim()).toBeTruthy();
    expect(response.grades?.measures?.[2]?.reason?.trim()).toBeTruthy();
  });

  test("reports an in-window grade under its own measure even without coverage", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(
        listed([
          grade("covered", day.from + hour, 9, 2),
          { ...grade("uncovered", day.from + hour, 17, 6), measure: "second" },
        ])
      )
    );
    const response = await answer(model);
    expect(response.grades?.measures).toMatchObject([
      { measure: "boot", runs: [{ commit: "covered" }] },
      { measure: "second", coverage: [], runs: null, added: null, reason: expect.any(String) },
    ]);
  });

  test("a covered sub-millisecond window at the end of a source piece has no pushes", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn((params) => [
        ...listed([grade("outside", day.to - 1, 9, 1)])(params),
        ...(Number(params.until) === day.to
          ? [coverage({ measure: "outside", covered_from: day.to - 1, covered_until: day.to - 1 })]
          : []),
      ])
    );
    const response = await answer(model, {
      from: "2026-12-26T23:59:59.999000001Z",
      to: "2026-12-27T00:00:00.000Z",
    });
    expect(response.grades).toMatchObject({
      reason: null,
      measures: [
        { measure: "boot", before: { commit: "outside" }, runs: [], added: null },
        { measure: "outside", coverage: [], before: null, runs: null, added: null },
      ],
    });
    expect(response.source?.observed_at).toBe(new Date(observe).toISOString());
    expect(response.grades?.measures?.[1]?.reason?.trim()).toBeTruthy();
  });

  test("exposes only the checked counts supported by each grade's evidence and state", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model);
    expect(response.grades?.measures?.[0]?.runs).toMatchObject([
      { commit: "build-only", build_functions: 7, build_proofs: 17, build_links: 27, points: null },
      {
        commit: "points-only",
        build_functions: null,
        build_proofs: null,
        build_links: null,
        points: 5,
      },
      {
        commit: "failed",
        build_functions: null,
        build_proofs: null,
        build_links: null,
        points: null,
      },
      {
        commit: "conflict",
        build_functions: null,
        build_proofs: null,
        build_links: null,
        points: null,
        reason: expect.stringContaining("two results disagree"),
      },
    ]);
    expect(response.grades?.measures?.[0]?.added).toBeNull();
  });

  test("reports a covered empty listing, keeps it after a timed-out refresh and drops it after a refusal", async () => {
    using model = provedRouteModel();
    await publish(model.db, standIn(listed([])));
    const covered = await answer(model);
    expect(covered.grades).toMatchObject({
      measures: [{ measure: "boot", before: null, runs: [], added: null }],
      reason: null,
    });
    expect(covered.grades?.measures?.[0]?.reason?.trim()).toBeTruthy();
    expect(covered.source).toMatchObject({
      observed_at: new Date(observe).toISOString(),
      published_at: window.to,
      reason: null,
    });

    await publish(
      model.db,
      standIn(() => {
        throw new StoreResponseError(504, undefined, "private exception payload");
      }),
      "g2",
      observe + hour
    );
    const kept = await answer(model);
    const timedOut = "the scoped grade read timed out (HTTP 504)";
    expect(kept.grades?.measures).toEqual(covered.grades?.measures);
    expect(kept.grades?.reason).toBe(timedOut);
    expect(kept.source?.reason).toBe(timedOut);
    expect(kept.source?.observed_at).toBe(covered.source?.observed_at as string);

    // The caller may have lost access to what was kept, so a refusal leaves no grade served.
    await publish(
      model.db,
      standIn(() => {
        throw new StoreResponseError(403, undefined, "private exception payload");
      }),
      "g3",
      observe + 2 * hour
    );
    const refused = await answer(model);
    const refusal = "the store refused the scoped grade read (HTTP 403)";
    expect(refused.grades).toEqual({ measures: [], reason: refusal });
    expect(refused.source).toEqual({
      observed_at: null,
      version: null,
      published_at: null,
      reason: refusal,
    });
    expect(JSON.stringify([kept, refused])).not.toContain("private exception payload");

    const otherProject = await answer(model, window, launch, "OTHER");
    expect(otherProject.source?.observed_at).toBeNull();
    expect(otherProject.source?.reason).toBe(
      "the selected experiment's scoped grades have not been read"
    );
  });

  test("orders runs pushed and graded at the same times by their workflow run IDs as numbers", async () => {
    using model = provedRouteModel();
    const tied = (
      commit: string,
      pushedAt: number,
      run: string,
      functions: number,
      points: number
    ) => ({
      ...grade(commit, pushedAt, functions, points),
      run_id: run,
    });
    await publish(
      model.db,
      standIn(
        listed([
          tied("before-999", day.from - hour, "999", 10, 1),
          tied("before-1000", day.from - hour, "1000", 17, 2),
          tied("last-1000", day.from + 2 * hour, "1000", 20, 3),
          tied("last-999", day.from + 2 * hour, "999", 30, 9),
        ])
      )
    );
    const response = await answer(model);
    expect(response.grades?.measures).toMatchObject([
      {
        measure: "boot",
        before: { commit: "before-1000", run_id: 1000 },
        runs: [{ commit: "last-999" }, { commit: "last-1000" }],
        added: { build_functions: 3, points: 1, covers_window: true },
        reason: null,
      },
    ]);
  });

  test("reports an empty answer of the scoped function as unknown", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(() => [])
    );
    const response = await answer(model);
    expect(response.grades).toEqual({
      measures: [],
      reason: "the scoped grade read lists no measure for exp-a",
    });
  });

  test("keeps a measure with short coverage unknown while another measure remains readable", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model);
    expect(response.grades?.measures).toMatchObject([
      { measure: "another-measure", added: { build_functions: 2, points: 3 }, reason: null },
      {
        measure: "boot",
        runs: null,
        added: null,
        reason: short,
      },
    ]);
  });

  test("a zero-length listing keeps its provider's coverage reason", async () => {
    using model = provedRouteModel();
    const reason = "The fixture's signed listing has not finished.";
    await publish(
      model.db,
      standIn(() => [coverage({ covered_from: day.from, covered_until: day.from, reason })])
    );
    const response = await answer(model);
    expect(response.source?.reason).toBe(reason);
    expect(response.grades?.reason).toBeNull();
    expect(response.grades?.measures?.[0]?.reason?.split(reason)).toHaveLength(2);
  });

  test("current pieces assigned to different runs cannot replace the prior scoped grades", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model);
    expect(response.grades?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual(["kept"]);
    expect(response.source?.observed_at).toBe(new Date(observe).toISOString());
  });

  test("a grade with no repository identity keeps its provider reason", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model);
    expect(response.grades?.measures?.[0]?.runs).toMatchObject([
      {
        commit: "unassigned",
        repository_id: null,
        repo: null,
        state: "refused",
        reason: expect.stringContaining(reason),
      },
    ]);
    expect(response.grades?.measures?.[0]?.added).toBeNull();
    expect(response.grades?.measures?.[0]?.reason).toContain(reason);
  });

  test("a malformed answer preserves the earlier grade and its observation time", async () => {
    using model = provedRouteModel();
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
    const response = await answer(model);
    expect(response.grades?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual(["kept"]);
    expect(response.grades?.reason).toContain("the store returned a malformed scoped grade answer");
    expect(response.source?.observed_at).toBe(new Date(observe).toISOString());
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
    { name: "a negative output count", fields: { result_count: -1 } },
    { name: "an empty repository name", fields: { repo: "" } },
    { name: "an empty commit", fields: { commit: "" } },
    { name: "an empty state", fields: { state: "" } },
  ])(
    "refuses a grade row with $name as a malformed answer, and keeps the earlier read",
    async ({ fields }) => {
      using model = provedRouteModel();
      await publish(model.db, standIn(listed([grade("kept", day.from, 31, 2)])));
      await publish(
        model.db,
        standIn(listed([{ ...grade("new", day.from + hour, 99, 9), ...fields }])),
        "g2",
        observe + hour
      );
      const response = await answer(model);
      expect(response.grades?.reason).toContain(
        "the store returned a malformed scoped grade answer"
      );
      expect(response.grades?.measures?.[0]?.runs?.map(({ commit }) => commit)).toEqual(["kept"]);
    }
  );

  test("reads a grade row whose every nullable field is null, and refuses none of them", async () => {
    using model = provedRouteModel();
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
      result_count: null,
      graded_at: null,
      loaded_at: null,
      decision_url: null,
      grade_failed: null,
      checked: { "built.functions": null, "built.proofs": null, "built.links": null, points: null },
      totals: { functions: null, proofs: null, links: null, points: null },
      evidence: { build: null, collector: null },
    };
    await publish(model.db, standIn(listed([unverified])));
    const response = await answer(model);
    expect(response.grades?.reason).toBeNull();
    expect(response.grades?.measures?.[0]?.runs).toEqual([
      {
        commit: null,
        pushed_at: new Date(day.from + hour).toISOString(),
        graded_at: null,
        build_functions: null,
        build_proofs: null,
        build_links: null,
        points: null,
        reason: "the scoped grade read does not name the workflow run of this push",
        repository_id: null,
        repo: null,
        branch: null,
        release_slug: null,
        release_commit: null,
        run_id: null,
        run_attempt: null,
        loaded_at: null,
        state: null,
        decision_url: null,
        totals: { functions: null, proofs: null, links: null, points: null },
      },
    ]);
  });

  test("reads a coverage row whose every nullable field is null, and the measure says why", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(() => [
        coverage({ state: null, covered_from: null, covered_until: null, listed_at: null }),
      ])
    );
    const response = await answer(model);
    expect(response.status).toBe(200);
    expect(response.grades).toEqual({
      measures: [
        {
          measure: "boot",
          coverage: [
            { covered_from: null, covered_until: null, listed_at: null, state: null, reason: null },
          ],
          before: null,
          runs: null,
          added: null,
          reason: "a scoped grade listing does not cover the window",
        },
      ],
      reason: "the scoped grade listing has no publication time",
    });
    expect(response.source).toEqual({
      observed_at: new Date(observe).toISOString(),
      version: null,
      published_at: null,
      reason:
        "the scoped grade listing has no publication time. a scoped grade listing does not cover the window",
    });
  });

  const privateText = "private fixture payload";
  const httpFailures: { name: string; status: number; code?: number; reason: string }[] = [
    {
      name: "provider code 46",
      status: 500,
      code: 46,
      reason: "the scoped grade read could not find its function (ClickHouse 46)",
    },
    {
      name: "provider code 60",
      status: 500,
      code: 60,
      reason: "the scoped grade read could not find its table (ClickHouse 60)",
    },
    { name: "HTTP 403", status: 403, reason: "the store refused the scoped grade read (HTTP 403)" },
    {
      name: "provider code 497",
      status: 403,
      code: 497,
      reason: "the store refused the scoped grade read (ClickHouse 497)",
    },
    {
      name: "provider code 159",
      status: 500,
      code: 159,
      reason: "the scoped grade read timed out (ClickHouse 159)",
    },
    {
      name: "provider code 209",
      status: 200,
      code: 209,
      reason: "the scoped grade read timed out (ClickHouse 209)",
    },
    { name: "HTTP 408", status: 408, reason: "the scoped grade read timed out (HTTP 408)" },
    { name: "HTTP 504", status: 504, reason: "the scoped grade read timed out (HTTP 504)" },
  ];

  async function viaHttp(db: Database, reply: () => Response) {
    using http = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: reply });
    await publish(db, createReader({ TRANSCRIPT_STORE_URL: http.url.href }));
  }

  async function assertUnreadFailure(model: Model, reason: string) {
    const response = await answer(model);
    expect(response.status).toBe(200);
    expect(response.source?.observed_at).toBeNull();
    expect(response.grades).toEqual({ measures: [], reason: expect.stringContaining(reason) });
    expect(response.source?.reason).toBe(response.grades?.reason ?? "");
    expect(JSON.stringify(response)).not.toContain(privateText);
    const saved = surfacePreparation(model.db, gradesSurfaceOf(project));
    expect(saved?.failedAt).toBe(observe);
    expect(saved?.reason).not.toContain(privateText);
  }

  test.each(httpFailures)(
    "propagates a typed scoped failure for $name",
    async ({ status, code, reason }) => {
      using model = provedRouteModel();
      await viaHttp(
        model.db,
        () =>
          new Response(privateText, {
            status,
            headers: code === undefined ? {} : { "X-ClickHouse-Exception-Code": String(code) },
          })
      );
      await assertUnreadFailure(model, reason);
    }
  );

  test.each([
    { name: "invalid JSON", body: privateText, count: 1 },
    { name: "invalid UTF-8", body: new Uint8Array([255]), count: 1 },
    { name: "short answer", body: "", count: 1 },
    { name: "successful status with no body", body: null, count: 1, status: 204 },
  ])("propagates a typed scoped failure for $name", async ({ body, count, status }) => {
    using model = provedRouteModel();
    await viaHttp(
      model.db,
      () =>
        new Response(body, {
          status,
          headers: { "X-ClickHouse-Summary": JSON.stringify({ result_rows: count }) },
        })
    );
    await assertUnreadFailure(model, "the store returned a malformed scoped grade answer");
  });

  test("propagates a typed scoped failure when the preparation budget expires", async () => {
    using model = provedRouteModel();
    const stalls: StoreReader = async function* (_sql, _params, _decode, signal) {
      signal.throwIfAborted();
      const { promise, resolve } = Promise.withResolvers<void>();
      signal.addEventListener("abort", () => resolve(), { once: true });
      await promise;
      signal.throwIfAborted();
    };
    await publish(model.db, stalls, "g", observe, 5);
    await assertUnreadFailure(
      model,
      "the scoped grade refresh timed out: its refresh took longer than 5 ms"
    );
  });

  test("a legacy grade failure reason remains readable without a typed failure", async () => {
    using model = provedRouteModel();
    const reason = "its refresh failed: the store refused the read (HTTP 403)";
    prepared(model.db, gradesSurfaceOf(project), null, reason);
    const response = await answer(model);
    expect(response.source).toMatchObject({ observed_at: null, reason });
    expect(response.grades).toEqual({ measures: [], reason });
  });

  test("a corrupt saved grade failure serves no kept grade and does not expose its payload", async () => {
    using model = provedRouteModel();
    await publish(model.db, standIn(listed([grade("kept", day.from, 31, 2)])));
    expect((await answer(model)).grades?.measures?.[0]?.runs).toHaveLength(1);
    // The receipt cannot show that the failure was not a refusal.
    model.db.run("UPDATE surface_preparations SET failed_at = ?, reason = ? WHERE surface = ?", [
      observe + hour,
      `grade-failure/v1:${JSON.stringify({ failure: { kind: "unknown" }, reason: privateText })}`,
      gradesSurfaceOf(project),
    ]);
    const response = await answer(model);
    expect(response.status).toBe(200);
    expect(response.grades).toEqual({
      measures: [],
      reason: "the saved scoped grade failure could not be read",
    });
    expect(JSON.stringify(response)).not.toContain(privateText);
  });

  test("grades age from the newest applicable listing through rereads and a failed observation", async () => {
    using model = provedRouteModel();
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
    const first = await answer(model);
    await publish(model.db, sameListing, "g2", observe + hour);
    const reread = await answer(model);
    await publish(
      model.db,
      standIn(() => {
        throw new StoreResponseError(504, undefined, privateText);
      }),
      "g3",
      observe + 2 * hour
    );
    const held = await answer(model);
    expect([first.status, reread.status, held.status]).toEqual([200, 200, 200]);
    expect([first, reread, held].map(({ source }) => source?.observed_at)).toEqual([
      "2026-12-27T02:00:00.000Z",
      "2026-12-27T03:00:00.000Z",
      "2026-12-27T03:00:00.000Z",
    ]);
    if (!first.sources) throw new Error("Expected a native Experiment receipt.");
    for (const response of [first, reread, held]) {
      expect(response.source).toMatchObject({ published_at: publication, version: publication });
      expect(response.grades?.measures).toMatchObject([
        { added: { build_functions: 13, points: 3, covers_window: true } },
      ]);
      const { sources } = response;
      if (!sources) throw new Error("Expected a native Experiment receipt.");
      const now = at("2026-12-27T04:30:00.000Z");
      // The page ages grades from the listing that published them and a source that sends no
      // publication time from the server's read.
      const ageMinutes = (time: string | null | undefined) =>
        time == null ? null : (now - at(time)) / 60_000;
      expect({
        grades: ageMinutes(sources.grades.published_at),
        sessions: ageMinutes(sources.sessions.observed_at),
        calls: ageMinutes(sources.calls.observed_at),
      }).toEqual({ grades: 390, sessions: 270, calls: 330 });
      expect(sources.merges).toEqual(first.sources.merges);
    }
    expect(held.grades?.reason).toBe("the scoped grade read timed out (HTTP 504)");
    const saved = surfacePreparation(model.db, gradesSurfaceOf(project));
    expect(saved).toMatchObject({
      generation: "g2",
      observedAt: observe + hour,
      failedAt: observe + 2 * hour,
    });
    await publish(model.db, sameListing, "g4", observe + 3 * hour);
    const recovered = await answer(model);
    expect(recovered.source).toEqual({
      observed_at: "2026-12-27T05:00:00.000Z",
      published_at: publication,
      version: publication,
      reason: null,
    });
    expect(recovered.grades?.reason).toBeNull();
    expect(surfacePreparation(model.db, gradesSurfaceOf(project))?.failedAt).toBeNull();
  });

  test("a kept grade listing without a listing timestamp has unknown publication age", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(() => [coverage({ listed_at: null })])
    );
    const response = await answer(model);
    expect(response.grades?.reason).toBe("the scoped grade listing has no publication time");
    expect(response.source).toMatchObject({
      observed_at: "2026-12-27T02:00:00.000Z",
      published_at: null,
      version: null,
    });
    expect(response.source?.reason).toBeTruthy();
  });

  test("a short grade listing has its own publication age even when changes are unknown", async () => {
    using model = provedRouteModel();
    await publish(
      model.db,
      standIn(() => [
        coverage({ covered_until: day.to - hour, listed_at: day.to - 2 * hour }),
        coverage({ covered_from: day.to, covered_until: day.to + hour, listed_at: day.to }),
      ])
    );
    const response = await answer(model);
    expect(response.status).toBe(200);
    expect(response.grades?.measures?.[0]).toMatchObject({ runs: null, added: null });
    expect(response.source).toMatchObject({
      observed_at: "2026-12-27T02:00:00.000Z",
      published_at: "2026-12-26T22:00:00.000Z",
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
       VALUES ('acme/exp-a', 'run-1', 'c1', ?1, ?1, 90, 2)`,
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
       VALUES ('acme/exp-a', 'run-1', 'c1', ?1, ?1, 90, 2, 1)`,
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
    if (sql === issueCoverageSql) yield decode({ markerThrough: null, completeFrom: null });
    // The store's state sets without the column of facts.
    if (sql === timeSplitSql.factsColumn()) yield decode({ n: "0" });
  };
  const { db } = openModel(":memory:", migrations);
  db.run(
    "INSERT INTO experiment_memberships VALUES ('exp-a', 'box-1', 's1', NULL, 'prover', ?, NULL, '[\"experiment_path\"]')",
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
      experimentId: "exp-a",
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
      experimentId: "exp-a",
      names: ["experiment_id", "project", "since", "until"],
    }))
  );
  expect(
    reads
      .filter((read) => read.surface === "experiment-issue-time")
      .map(({ sql }) => [...new Set(sql.match(/\bevents\s*\.\s*\w+/gi))])
  ).toEqual([["events.session_issue_time_coverage"]]);
  // The time split reads each member by its key: here one, with no worker launch, no pull request
  // and no issue, so no read by issue, project or repository is asked. The cut guard checks the
  // member's host before the reads, and its host and its session after them.
  expect(
    reads
      .filter((read) => read.surface === "experiment-time-split")
      .map(({ sql }) => [...new Set(sql.match(/\b(?:events|transcripts)\s*\.\s*\w+/gi))])
  ).toEqual([
    [],
    ["transcripts.loads", "transcripts.load_starts"],
    ["transcripts.sessions_latest"],
    ["events.session_state_sets"],
    ["transcripts.messages"],
    ["transcripts.messages"],
    ["transcripts.messages"],
    ["transcripts.tool_calls"],
    ["events.tool_call_days_scoped"],
    ["events.legion_worker_events_public"],
    ["transcripts.messages"],
    ["events.dispatch_events_public"],
    ["transcripts.loads", "transcripts.load_starts"],
    ["transcripts.resets", "transcripts.tool_calls", "transcripts.sessions", "transcripts.loads"],
  ]);
});
