import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { createReader, type StoreReader } from "../../sources/store";
import { readGraded } from "./graded";
import { gradesRefresh } from "./grades";
import { migrations } from "./index";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
const database = `scoped_grade_standin_${crypto.randomUUID().replaceAll("-", "")}`;
const table = `${database}.grade_rows`;
const view = `${database}.experiment_grade_facts_scoped`;
const project = "TEST";
const experiment = "example-label";
const from = Date.parse("2026-12-26T00:00:00Z");
const to = Date.parse("2026-12-27T00:00:00Z");
const hour = 3_600_000;
const budget = 15_000;
let created = false;

async function statement(body: string) {
  const response = await fetch(clickhouse ?? "", { method: "POST", body });
  if (!response.ok)
    throw new Error(`ClickHouse refused the grade fixture: ${await response.text()}`);
}

describe.skipIf(!clickhouse)("Experiment grades through the scoped ClickHouse wire", () => {
  beforeAll(async () => {
    await statement("CREATE DATABASE IF NOT EXISTS transcripts");
    await statement(`CREATE DATABASE ${database} ENGINE = Memory`);
    created = true;
    // The contract's types (LINUX-2194 plan v418, line 304): times are `DateTime64(3, 'UTC')`,
    // bounds included, so the read's own conversion and binding meet them on the wire.
    await statement(`CREATE TABLE ${table} (
      kind String, project String, measure String, experiment_id String, run_key String,
      state Nullable(String), reason Nullable(String),
      covered_from Nullable(DateTime64(3, 'UTC')), covered_until Nullable(DateTime64(3, 'UTC')),
      listed_at Nullable(DateTime64(3, 'UTC')), repository_id Nullable(UInt64),
      repo Nullable(String), branch Nullable(String), \`commit\` Nullable(String),
      release_slug Nullable(String), release_commit Nullable(String), run_id Nullable(UInt64),
      run_attempt Nullable(UInt32), pushed_at Nullable(DateTime64(3, 'UTC')),
      graded_at Nullable(DateTime64(3, 'UTC')), loaded_at Nullable(DateTime64(3, 'UTC')),
      ci_run Nullable(String), result_count Nullable(UInt32), decision_url Nullable(String),
      grade_failed Nullable(UInt8), checked Map(String, Float64), totals Map(String, Float64),
      evidence Map(String, String)
    ) ENGINE = Memory`);
    await statement(`CREATE VIEW ${view} AS SELECT * FROM ${table}
      WHERE project = {project:String} AND experiment_id = {experiment_id:String} AND (
        (kind = 'coverage' AND covered_from < {until:DateTime64(3, 'UTC')}
          AND covered_until > {since:DateTime64(3, 'UTC')}) OR
        (kind = 'grade' AND pushed_at >= {since:DateTime64(3, 'UTC')}
          AND pushed_at < {until:DateTime64(3, 'UTC')})
      )`);
    const text = (ms: number) => new Date(ms).toISOString().replace("T", " ").replace("Z", "");
    const attribution = {
      project,
      experiment_id: experiment,
      measure: "boot",
      run_key: "attempt-1",
    };
    const coverage = {
      kind: "coverage",
      ...attribution,
      state: "complete",
      covered_from: text(from - 168 * hour),
      covered_until: text(to),
      listed_at: text(to),
    };
    const grade = {
      kind: "grade",
      ...attribution,
      state: "graded",
      repository_id: 401,
      repo: "unrelated-owner/supplied-by-store",
      branch: "feature/boot",
      run_attempt: 1,
      result_count: 1,
      grade_failed: 0,
      totals: { points: 100, functions: 1000 },
      evidence: { build: "ok", collector: "ok" },
    };
    const fixtures = [
      coverage,
      ...[
        { revision: "before", run: 1, at: from - 1, functions: 12, points: 5, outputs: 1 },
        { revision: "ambiguous", run: 6, at: from, functions: 40, points: 8, outputs: 2 },
        { revision: "first", run: 2, at: from + 1, functions: 20, points: 6, outputs: 1 },
        { revision: "upper", run: 3, at: from + 2, functions: 500, points: 90, outputs: 1 },
      ].map(({ revision, run, at, functions, points, outputs }) => ({
        ...grade,
        commit: revision,
        run_id: run,
        pushed_at: text(at),
        graded_at: text(at + hour),
        loaded_at: text(at + 2 * hour),
        result_count: outputs,
        checked: { "built.functions": functions, points },
      })),
      {
        ...grade,
        commit: "other-label",
        run_id: 4,
        pushed_at: text(from + 1),
        experiment_id: "other",
      },
      { ...grade, commit: "other-project", run_id: 5, pushed_at: text(from + 1), project: "OTHER" },
    ];
    await statement(
      `INSERT INTO ${table} FORMAT JSONEachRow\n${fixtures.map((row) => JSON.stringify(row)).join("\n")}`
    );
  });

  afterAll(async () => {
    if (created) await statement(`DROP DATABASE ${database}`);
  });

  test("binds the same four parameters, reads DateTime64 times exactly and an output count", async () => {
    const model = openModel(":memory:", migrations);
    try {
      model.db.run(
        `INSERT INTO experiment_memberships
         VALUES (?, 'host', 'member', NULL, 'prover', ?, NULL, '["experiment_path"]')`,
        [experiment, from]
      );
      const read = createReader({ TRANSCRIPT_STORE_URL: clickhouse });
      const scoped = "events.experiment_grade_facts_scoped";
      const store: StoreReader = (sql, params, decode, signal, seconds) => {
        const objects = sql.match(/\bevents\.\w+\b/g);
        if (objects?.length !== 1 || objects[0] !== scoped)
          throw new Error("The fixture answers only the scoped grade read.");
        return read(sql.replace(scoped, view), params, decode, signal, seconds);
      };
      const cut = { from, to, previous: null, observedAt: to + 3 * hour };
      const prepared = await prepareSurfaces(
        model.db,
        surfaceGenerationRead(model.db, "experiment_memberships"),
        [gradesRefresh(store, project)],
        cut,
        new AbortController().signal,
        budget
      );
      writeSurfaces(model.db, prepared, "g", cut.observedAt, budget);
      const { graded, source } = readGraded(
        model.db,
        [experiment],
        { from, to: from + 2 },
        project
      );
      expect(source).toEqual({
        observedAt: "2026-12-27T03:00:00.000Z",
        publishedAt: "2026-12-27T00:00:00.000Z",
        version: "2026-12-27T00:00:00.000Z",
        reason: null,
      });
      expect(graded).toMatchObject({
        measures: [
          {
            before: {
              commit: "before",
              pushedAt: "2026-12-25T23:59:59.999Z",
              functions: 12,
              points: 5,
            },
            runs: [
              {
                commit: "ambiguous",
                pushedAt: "2026-12-26T00:00:00.000Z",
                functions: null,
                points: null,
                reason: "the scoped grade read counts 2 outputs for this grading attempt",
              },
              {
                commit: "first",
                repo: "unrelated-owner/supplied-by-store",
                pushedAt: "2026-12-26T00:00:00.001Z",
                gradedAt: "2026-12-26T01:00:00.001Z",
                loadedAt: "2026-12-26T02:00:00.001Z",
                functions: 20,
                points: 6,
              },
            ],
            added: { functions: 8, points: 1, coversWindow: true },
            reason: null,
          },
        ],
        reason: null,
      });
    } finally {
      model.close();
    }
  });
});
