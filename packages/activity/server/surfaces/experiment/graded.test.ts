import { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { readGraded } from "./graded";
import { gradeMigrations, gradesSurface } from "./grades";

const at = (iso: string) => Date.parse(iso);
const from = at("2026-12-26T12:00:00Z");
const to = at("2026-12-27T12:00:00Z");

function model(read = true) {
  const db = new Database(":memory:");
  db.run(`CREATE TABLE surface_preparations (surface TEXT PRIMARY KEY, generation_id TEXT,
    observed_at INTEGER, complete_from INTEGER, failed_at INTEGER, reason TEXT) WITHOUT ROWID, STRICT`);
  for (const migration of gradeMigrations) db.run(migration.sql);
  if (read)
    db.run("INSERT INTO surface_preparations VALUES (?, 'g1', ?, NULL, NULL, NULL)", [
      gradesSurface,
      to,
    ]);
  return db;
}

type Grade = { repo?: string; pushed: string; functions?: number | null; points?: number | null };

function grades(db: Database, rows: Grade[]) {
  const insert =
    db.query(`INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at,
    functions, proofs, links, points, verified_bytes) VALUES (?, ?, ?, ?, ?, ?, NULL, NULL, ?, NULL)`);
  rows.forEach((row, index) => {
    const pushed = at(row.pushed);
    insert.run(
      row.repo ?? "acme/linux-exp-one",
      `run-${index}`,
      `c${index}`,
      pushed,
      pushed + 600_000,
      row.functions === undefined ? 0 : row.functions,
      row.points === undefined ? 0 : row.points
    );
  });
}

describe("an experiment's graded change over a window", () => {
  test("runs from the last grade pushed before the window to the newest in it, and covers the window", () => {
    const db = model();
    grades(db, [
      { pushed: "2026-12-26T06:00:00Z", functions: 80 },
      { pushed: "2026-12-26T18:00:00Z", functions: 90 },
      { pushed: "2026-12-27T06:00:00Z", functions: 97, points: 2 },
      { pushed: "2026-12-27T13:00:00Z", functions: 120 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to);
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
    const graded = readGraded(db, ["linux-exp-one"], from, to);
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
    const graded = readGraded(db, ["linux-exp-one"], from, to);
    expect(graded.functionsAdded).toBeNull();
    expect(graded.pointsAdded).toBe(2);
  });

  test("a repository the pipeline holds no grade of makes every total unknown, and says why", () => {
    const db = model();
    grades(db, [{ pushed: "2026-12-27T06:00:00Z", functions: 5 }]);
    const graded = readGraded(db, ["linux-exp-one", "linux-exp-two"], from, to);
    expect(graded.functionsAdded).toBeNull();
    expect(graded.pointsAdded).toBeNull();
    expect(graded.coversWindow).toBe(false);
    expect(graded.reason).toContain("holds no grade of linux-exp-two");
  });

  test("before any refresh read the grades, every count is unknown", () => {
    const graded = readGraded(model(false), ["linux-exp-one"], from, to);
    expect(graded).toEqual({
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: "the grades have not been read yet",
    });
  });
});
