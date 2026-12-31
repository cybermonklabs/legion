import { afterEach, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type Model, openModel } from "../../model";
import { admit, ReaderError, type ReadRequest, readModel } from "./read";

const temp = temporaryDirectories("activity-ask-read", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const generation = "read-generation";
const at = Date.parse("2025-01-02T00:00:00.000Z");
const models: Model[] = [];
afterEach(() => {
  for (const model of models.splice(0)) model.close();
});

function fixture() {
  const model = openModel(":memory:");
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
// parameter that a statement does not use. Statements that read no title show no session.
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
    shown: { sessions: [], revision: expect.any(String) },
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

// Fails if the computed evidence is read outside the snapshot transaction or omitted from its copy.
test("a computed exploration table reads inside the snapshot transaction", () => {
  const model = fixture();
  const read = () =>
    readModel(model, {
      generation,
      statements: [],
      explore: {
        tables: [],
        rows: [],
        built: [
          {
            name: "computed",
            columns: ["issue_key"],
            read(db: typeof model.db) {
              expect(db.inTransaction).toBe(true);
              return db
                .query<{ issue_key: string }, []>(
                  "SELECT issue_key FROM issues ORDER BY issue_key LIMIT 1"
                )
                .all()
                .map(({ issue_key }) => [issue_key]);
            },
          },
        ],
        sql: "SELECT issue_key FROM computed",
        limit: 5,
      },
    });
  expect(read).not.toThrow();
  expect(read().explore?.rows).toEqual([{ issue_key: "DEMO-1" }]);
});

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

const candidates = [
  { name: "issues", sql: "SELECT issue_key, project FROM issues", params: {} },
  { name: "session_links", sql: "SELECT issue_key, title AS session_id FROM issues", params: {} },
];
const given = [{ name: "pull_request_events", columns: ["number", "issue_key"], rows: [] }];

// Fails if the tables come from the SQL text: a string literal or a CTE with a table's name
// would then count as a read.
test("admit lists only the tables that SQLite's plan opens", () => {
  const model = fixture();
  const read = (sql: string) => admit(model, candidates, given, sql).tables.sort();
  expect(read("SELECT 'pull_request_events' AS label, count(*) AS n FROM issues")).toEqual([
    "issues",
  ]);
  expect(read("WITH issues AS (SELECT 1 AS n) SELECT n FROM issues")).toEqual([]);
  expect(read("SELECT 1 AS n")).toEqual([]);
  expect(
    read(
      "SELECT i.issue_key FROM issues i JOIN pull_request_events p USING (issue_key) WHERE i.issue_key IN (SELECT issue_key FROM session_links)"
    )
  ).toEqual(["issues", "pull_request_events", "session_links"]);
});

// Fails if anything but one read-only SELECT, VALUES or WITH statement is admitted. DELETE
// without WHERE compiles to Clear and opens no write cursor, and ATTACH, VACUUM INTO and PRAGMA
// open none either, so a check for write cursors alone misses all four.
test("admit accepts one read-only statement and refuses everything else", () => {
  const model = fixture();
  for (const sql of [
    "DELETE FROM issues",
    "DELETE FROM issues RETURNING issue_key",
    "INSERT INTO issues VALUES ('DEMO-9', 'DEMO')",
    "ATTACH DATABASE 'other.db' AS other",
    "VACUUM INTO 'copy.db'",
    "PRAGMA temp_store = 1",
    "SELECT 1; DROP TABLE issues",
    "SELECT load_extension('x')",
    "SELECT missing FROM issues",
  ])
    expect(failure(() => admit(model, candidates, given, sql)).code).toBe("invalid_sql");
  for (const sql of [
    "SELECT 1 AS n -- a note",
    "SELECT 1 AS n;",
    "VALUES (1)",
    "WITH x AS (SELECT 1 AS n) SELECT n FROM x",
    "SELECT value FROM json_each('[1, 2]')",
  ])
    expect(admit(model, candidates, given, sql).sql).toStartWith(sql.replace(/;$/, ""));
});

// Fails if readModel runs SQL that admission did not check: VACUUM INTO writes a file even when
// the database is query-only.
test("readModel refuses exploration SQL that admission refuses, and writes no file", () => {
  const model = fixture();
  const target = join(temp(), "copy.db");
  const error = failure(() => explore(model, `VACUUM INTO '${target}'`));
  expect(error.code).toBe("invalid_sql");
  expect(existsSync(target)).toBe(false);
});

// Fails if exploration returns more than about 1 MB of row data.
test("explore stops at the result byte cap and marks the result truncated", () => {
  const result = explore(
    fixture(),
    "SELECT issue_key, replace(hex(zeroblob(300000)), '0', 'x') AS big FROM issues ORDER BY issue_key"
  ).explore;
  expect(result?.rows.map(({ issue_key }) => issue_key)).toEqual(["DEMO-1"]);
  expect(result?.truncated).toBe(true);
});

// Fails if the cap counts characters: each "€" is one character and three bytes of UTF-8.
test("the result cap counts UTF-8 bytes", () => {
  const result = explore(
    fixture(),
    "SELECT issue_key, replace(hex(zeroblob(100000)), '0', '€') AS big FROM issues ORDER BY issue_key"
  ).explore;
  expect(result?.rows.map(({ issue_key }) => issue_key)).toEqual(["DEMO-1"]);
  expect(result?.truncated).toBe(true);
});

// Fails if a blob reaches the answer as a byte array, which JSON turns into an object of numbers.
test("a blob in the result reads as an SQLite hex literal", () => {
  expect(explore(fixture(), "SELECT x'01ff' AS b").explore?.rows).toEqual([{ b: "x'01ff'" }]);
});

// Fails if model SQL can spill sorts and temporary tables to files (this SQLite build defaults to
// files, TEMP_STORE=1), which no memory limit on the process would bound.
test("model SQL keeps temporary data in memory", () => {
  expect(explore(fixture(), "SELECT temp_store FROM pragma_temp_store").explore?.rows).toEqual([
    { temp_store: 2 },
  ]);
});
