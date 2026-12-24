import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type Model, openModel } from "../../model";
import { ReaderError, type ReadRequest, readModel } from "./read";

const temp = temporaryDirectories("activity-ask-read");
const generation = "read-generation";
const at = Date.parse("2025-01-02T00:00:00.000Z");
const models: Model[] = [];
afterEach(() => {
  for (const model of models.splice(0)) model.close();
});

function fixture() {
  const model = openModel(join(temp(), "model.sqlite"));
  models.push(model);
  model.db.run(
    "UPDATE generation SET id = ?, start_at = ?, end_at = ?, observed_at = ?, published_at = ?",
    [generation, at - 86_400_000, at, at, at]
  );
  model.db.run(`INSERT INTO issues VALUES
    ('DEMO-1', 'DEMO', 'First', 'open'),
    ('DEMO-2', 'DEMO', 'Second', 'done'),
    ('OTHER-1', 'OTHER', 'Outside', 'open')`);
  return model;
}

function failure(read: () => unknown): ReaderError {
  try {
    read();
  } catch (error) {
    if (error instanceof ReaderError) return error;
    throw error;
  }
  throw new Error("The read succeeded.");
}

// Fails if the read ignores `limit`, reports `truncated` at exactly `limit` rows, or refuses a
// parameter that a statement does not use.
test("statements return at most limit rows and say when more rows exist", () => {
  const model = fixture();
  const sql = "SELECT issue_key FROM issues WHERE project = $project ORDER BY issue_key";
  expect(
    readModel(model, {
      generation,
      statements: [
        { name: "first", sql, params: { project: "DEMO", from: at - 1 }, limit: 1 },
        { name: "exact", sql, params: { project: "DEMO" }, limit: 2 },
      ],
    })
  ).toEqual({
    generation,
    results: {
      first: { rows: [{ issue_key: "DEMO-1" }], truncated: true },
      exact: { rows: [{ issue_key: "DEMO-1" }, { issue_key: "DEMO-2" }], truncated: false },
    },
  });
});

// Fails if the read skips the generation check.
test("a changed generation gives stale_generation", () => {
  const model = fixture();
  const error = failure(() =>
    readModel(model, {
      generation: "earlier-generation",
      statements: [{ name: "count", sql: "SELECT 1 AS n", params: {}, limit: 1 }],
    })
  );
  expect(error.code).toBe("stale_generation");
});

function explore(model: Model, sql: string, limit = 10) {
  const request: ReadRequest = {
    generation,
    statements: [],
    explore: {
      tables: [
        {
          name: "issues",
          sql: "SELECT issue_key, project FROM issues WHERE project = $project",
          params: { project: "DEMO", to: at },
        },
        { name: "none", sql: "SELECT issue_key FROM issues WHERE 0", params: {} },
      ],
      rows: [
        {
          name: "pulls",
          columns: ["number", "issue_key"],
          rows: [
            [7, "DEMO-1"],
            [8, "DEMO-1"],
          ],
        },
      ],
      sql,
      limit,
    },
  };
  return readModel(model, request);
}

// Fails if a table holds rows its SQL did not select, if a table with no rows is not created, if
// the given rows are not inserted, or if a count or `truncated` is wrong.
test("explore runs model SQL over only the rows the table SQL selected", () => {
  const model = fixture();
  const sql = `SELECT i.issue_key, count(p.number) AS pulls, (SELECT count(*) FROM none) AS none
    FROM issues i LEFT JOIN pulls p USING (issue_key) GROUP BY i.issue_key ORDER BY i.issue_key`;
  expect(explore(model, sql).explore).toEqual({
    columns: ["issue_key", "pulls", "none"],
    rows: [
      { issue_key: "DEMO-1", pulls: 2, none: 0 },
      { issue_key: "DEMO-2", pulls: 0, none: 0 },
    ],
    truncated: false,
    counts: { issues: 2, none: 0, pulls: 2 },
  });
  const cut = explore(model, sql, 1).explore;
  expect(cut?.rows).toEqual([{ issue_key: "DEMO-1", pulls: 2, none: 0 }]);
  expect(cut?.truncated).toBe(true);
});

// Fails if model SQL runs on the read model connection, or on a database that attached it.
test("model SQL cannot see the read model", () => {
  const error = failure(() => explore(fixture(), "SELECT count(*) FROM generation"));
  expect(error.code).toBe("invalid_sql");
  expect(error.message).toContain("no such table: generation");
});

// Fails if the memory database lets model SQL write.
test("model SQL cannot write to the memory database", () => {
  const error = failure(() => explore(fixture(), "DELETE FROM issues RETURNING issue_key"));
  expect(error.code).toBe("invalid_sql");
});
