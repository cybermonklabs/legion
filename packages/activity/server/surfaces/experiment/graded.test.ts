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
  db.run(gradeMigrations[0].sql);
  if (read)
    db.run("INSERT INTO surface_preparations VALUES (?, 'g1', ?, NULL, NULL, NULL)", [
      gradesSurface,
      to,
    ]);
  return db;
}

type Grade = {
  repo?: string;
  run: number;
  started: string;
  functions?: number | null;
  points?: number;
  open?: number | null;
  unread?: string;
};

function grades(db: Database, rows: Grade[]) {
  const insert =
    db.query(`INSERT INTO experiment_grades (repo, run_id, commit_sha, started_at, finished_at,
    pushed_at, graded_at, functions, proofs, links, points, open_points, verified_bytes, unread)
    VALUES (?, ?, ?, ?, ?, NULL, NULL, ?, NULL, NULL, ?, ?, NULL, ?)`);
  for (const row of rows) {
    const started = at(row.started);
    insert.run(
      row.repo ?? "acme/linux-exp-one",
      row.run,
      `c${row.run}`,
      started,
      started + 600_000,
      row.unread ? null : row.functions === undefined ? 0 : row.functions,
      row.unread ? null : (row.points ?? 0),
      row.unread ? null : (row.open ?? null),
      row.unread ?? null
    );
  }
}

describe("an experiment's graded change over a window", () => {
  test("runs from the last grade before the window to the newest in it, and covers the window", () => {
    const db = model();
    grades(db, [
      { run: 1, started: "2026-12-26T06:00:00Z", functions: 80 },
      { run: 2, started: "2026-12-26T18:00:00Z", functions: 90 },
      { run: 3, started: "2026-12-27T06:00:00Z", functions: 97, points: 2 },
      { run: 4, started: "2026-12-27T08:00:00Z", unread: "the run ended cancelled" },
      { run: 5, started: "2026-12-27T13:00:00Z", functions: 120 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to);
    expect(graded.reason).toBeNull();
    expect(graded.functionsAdded).toBe(17);
    expect(graded.pointsAdded).toBe(2);
    expect(graded.coversWindow).toBe(true);
    const repository = graded.repositories[0];
    expect(repository?.before?.commit).toBe("c1");
    expect(repository?.grades.map((grade) => grade.commit)).toEqual(["c2", "c3"]);
    expect(repository?.unread).toEqual([
      { commit: "c4", startedAt: "2026-12-27T08:00:00.000Z", reason: "the run ended cancelled" },
    ]);
  });

  test("with no grade before the window, it runs from the window's first grade and does not cover it", () => {
    const db = model();
    grades(db, [
      { run: 2, started: "2026-12-26T18:00:00Z", functions: 88 },
      { run: 3, started: "2026-12-27T06:00:00Z", functions: 118 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to);
    expect(graded.functionsAdded).toBe(30);
    expect(graded.coversWindow).toBe(false);
    expect(graded.repositories[0]?.added?.from).toBe("2026-12-26T18:10:00.000Z");
  });

  test("a target grade counts points and leaves the functions unknown", () => {
    const db = model();
    grades(db, [
      { run: 1, started: "2026-12-26T06:00:00Z", functions: null, points: 0, open: 2 },
      { run: 2, started: "2026-12-27T03:00:00Z", functions: null, points: 2, open: 0 },
    ]);
    const graded = readGraded(db, ["linux-exp-one"], from, to);
    expect(graded.functionsAdded).toBeNull();
    expect(graded.pointsAdded).toBe(2);
    expect(graded.repositories[0]?.grades[0]?.openPoints).toBe(0);
  });

  test("a window with only unread runs, or a repository never listed, has an unknown change and says why", () => {
    const db = model();
    grades(db, [
      { run: 1, started: "2026-12-27T06:00:00Z", unread: "the run kept no grade result" },
    ]);
    db.run(
      "INSERT INTO experiment_grade_repos VALUES ('acme/linux-exp-two', 1, 'GitHub answered 404')"
    );
    const graded = readGraded(db, ["linux-exp-one", "linux-exp-two"], from, to);
    expect(graded.functionsAdded).toBeNull();
    expect(graded.pointsAdded).toBeNull();
    expect(graded.repositories[0]?.added).toBeNull();
    expect(graded.reason).toContain("linux-exp-two (GitHub answered 404)");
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
