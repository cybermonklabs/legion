import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { createReader, type StoreReader } from "../../sources/store";
import { clickhouseUrl } from "./clickhouse.fixture";
import { readGraded } from "./graded";
import { gradesRefresh } from "./grades";
import { migrations } from "./index";

const clickhouse = clickhouseUrl(import.meta.file);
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
    await statement(`CREATE TABLE ${table} (
      kind String, project String, measure String, experiment_id String, run_key String,
      state Nullable(String), reason Nullable(String), covered_from Nullable(Int64),
      covered_until Nullable(Int64), listed_at Nullable(Int64), repository_id Nullable(UInt64),
      repo Nullable(String), branch Nullable(String), \`commit\` Nullable(String),
      release_slug Nullable(String), release_commit Nullable(String), run_id Nullable(String),
      run_attempt Nullable(UInt32), pushed_at Nullable(Int64), graded_at Nullable(Int64),
      loaded_at Nullable(Int64), decision_url Nullable(String), grade_failed Nullable(UInt8),
      checked Map(String, Float64), totals Map(String, Float64), evidence Map(String, String)
    ) ENGINE = Memory`);
    await statement(`CREATE VIEW ${view} AS SELECT * REPLACE (toDateTime64(pushed_at / 1000, 3, 'UTC') AS pushed_at)
      FROM (SELECT * FROM ${table}
      WHERE project = {project:String} AND experiment_id = {experiment_id:String} AND (
        (kind = 'coverage' AND covered_from < {until:Int64} AND covered_until > {since:Int64}) OR
        (kind = 'grade' AND pushed_at >= {since:Int64} AND pushed_at < {until:Int64})
      ))`);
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
      covered_from: from - 168 * hour,
      covered_until: to,
      listed_at: to,
    };
    const grade = {
      kind: "grade",
      ...attribution,
      state: "graded",
      repository_id: 401,
      repo: "unrelated-owner/supplied-by-store",
      branch: "feature/boot",
      run_attempt: 1,
      grade_failed: 0,
      totals: { points: 100, functions: 1000 },
      evidence: { build: "ok", collector: "ok" },
    };
    const fixtures = [
      coverage,
      ...[
        { revision: "before", at: from - 1, functions: 12, points: 5 },
        { revision: "first", at: from + 1, functions: 20, points: 6 },
        { revision: "upper", at: from + 2, functions: 500, points: 90 },
      ].map(({ revision, at, functions, points }) => ({
        ...grade,
        commit: revision,
        run_id: revision,
        pushed_at: at,
        graded_at: at + hour,
        loaded_at: at + 2 * hour,
        checked: { "built.functions": functions, points },
      })),
      { ...grade, commit: "other-label", run_id: "4", pushed_at: from + 1, experiment_id: "other" },
      { ...grade, commit: "other-project", run_id: "5", pushed_at: from + 1, project: "OTHER" },
    ];
    await statement(
      `INSERT INTO ${table} FORMAT JSONEachRow\n${fixtures.map((row) => JSON.stringify(row)).join("\n")}`
    );
  });

  afterAll(async () => {
    if (created) await statement(`DROP DATABASE ${database}`);
  });

  test("binds the same four parameters, decodes a real listing and separates the prior push", async () => {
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
        refreshReason: null,
      });
      expect(graded).toMatchObject({
        repositories: [
          {
            repo: "unrelated-owner/supplied-by-store",
            before: { commit: "before", functions: 12, points: 5 },
            grades: [{ commit: "first", functions: 20, points: 6 }],
            added: { functions: 8, points: 1, coversWindow: true },
          },
        ],
        functionsAdded: 8,
        pointsAdded: 1,
        measures: [
          {
            before: { commit: "before" },
            runs: [{ commit: "first", functions: 20, points: 6 }],
            added: { functions: 8, points: 1, coversWindow: true },
            reason: null,
          },
        ],
      });
    } finally {
      model.close();
    }
  });
});
