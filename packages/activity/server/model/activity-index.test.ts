import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import {
  activityIndexMigrationSql,
  loadActivityPoints,
  publishActivityIndex,
  readIndexedActivity,
} from "./activity-index.js";

const from = Date.UTC(2026, 0, 1) + 1234;
const minute = 60_000;
const always = { from_at: -1, to_at: Number.MAX_SAFE_INTEGER };
const issueRows = `WITH RECURSIVE population AS (
  SELECT DISTINCT rowKey, host, session_id, from_at, to_at FROM membership WHERE rowKey != $exclude
)`;
const scopeTotal = `WITH RECURSIVE population AS (
  SELECT DISTINCT '' AS rowKey, host, session_id, from_at, to_at FROM membership WHERE rowKey != $exclude
)`;

function fixture() {
  const db = new Database(":memory:", { strict: true });
  db.run(`CREATE TABLE activity (
      host TEXT NOT NULL, session_id TEXT NOT NULL, at INTEGER NOT NULL,
      count INTEGER NOT NULL CHECK (count > 0), PRIMARY KEY (host, session_id, at)
    ) STRICT;
    CREATE INDEX activity_time ON activity (at);
    CREATE TABLE membership (
      rowKey TEXT, host TEXT, session_id TEXT,
      from_at INTEGER NOT NULL DEFAULT ${always.from_at}, to_at INTEGER NOT NULL DEFAULT ${always.to_at}
    ) STRICT;
    ${activityIndexMigrationSql}`);
  return db;
}

function points(db: Database, host: string, session: string, ...times: number[]) {
  const insert = db.query("INSERT INTO activity VALUES (?, ?, ?, 4)");
  for (const at of times) insert.run(host, session, at);
}

test("counts distinct host and session pairs per row and bucket from an exact anchor", () => {
  using db = fixture();
  db.run(`INSERT INTO membership (rowKey, host, session_id) VALUES ('A', 'east', 'one'),
    ('A', 'west', 'one'), ('B', 'east', 'one'), ('B', 'east', 'one'), ('B', 'east', 'empty'),
    ('B', 'east', 'boundary'), ('excluded', 'other', 'one')`);
  const to = from + 3 * minute + 500;
  points(db, "east", "one", from + minute, from - 1, from + minute - 1, from, from + 3 * minute);
  points(db, "west", "one", from + 1);
  points(db, "east", "boundary", from - 1, to);
  points(db, "other", "one", from + 2 * minute);
  db.transaction(() => publishActivityIndex(db, true))();

  const bounds = { from, to, bucket: minute, exclude: "excluded" };
  expect(readIndexedActivity(db, issueRows, bounds)).toEqual([
    { rowKey: "A", bucket: 0, count: 2 },
    { rowKey: "A", bucket: 1, count: 1 },
    { rowKey: "A", bucket: 3, count: 1 },
    { rowKey: "B", bucket: 0, count: 1 },
    { rowKey: "B", bucket: 1, count: 1 },
    { rowKey: "B", bucket: 3, count: 1 },
  ]);
  expect(readIndexedActivity(db, scopeTotal, bounds)).toEqual([
    { rowKey: "", bucket: 0, count: 2 },
    { rowKey: "", bucket: 1, count: 1 },
    { rowKey: "", bucket: 3, count: 1 },
  ]);
  const wrongScope = `WITH RECURSIVE population AS (
    SELECT DISTINCT rowKey, host, session_id, from_at, to_at FROM membership WHERE rowKey = $exclude
  )`;
  expect(readIndexedActivity(db, wrongScope, { ...bounds, exclude: "missing" })).toEqual([]);
});

test("replaces changed sessions, removes withdrawals and prunes a rolling cut", () => {
  using db = fixture();
  db.run(`INSERT INTO membership (rowKey, host, session_id) VALUES ('A', 'east', 'one'),
    ('A', 'east', 'removed'), ('A', 'east', 'expired'), ('A', 'east', 'new'), ('B', 'west', 'one')`);
  points(db, "east", "one", from + 2 * minute);
  points(db, "east", "removed", from + 2 * minute);
  points(db, "east", "expired", from + 2);
  points(db, "west", "one", from + 3 * minute);
  db.transaction(() => publishActivityIndex(db, true))();

  db.run(`CREATE TEMP TABLE changed_sessions (
    host TEXT, session_id TEXT, PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
  CREATE TEMP TABLE stage_activity_boundary (
    host TEXT, session_id TEXT, PRIMARY KEY (host, session_id)
  ) WITHOUT ROWID, STRICT;
  INSERT INTO stage_activity_boundary VALUES ('west', 'one');
  INSERT INTO changed_sessions VALUES ('east', 'one'), ('east', 'removed'), ('east', 'new');`);
  db.transaction(() => {
    db.run("DELETE FROM activity WHERE at < ?", [from + minute]);
    db.run(
      "DELETE FROM activity WHERE (host, session_id) IN (SELECT host, session_id FROM changed_sessions)"
    );
    points(db, "east", "one", from + 3 * minute);
    points(db, "east", "new", from + 3 * minute + 1);
    points(db, "west", "one", from + 2 * minute);
    publishActivityIndex(db, false);
  })();

  const bounds = { from, to: from + 4 * minute, bucket: minute, exclude: "missing" };
  expect(readIndexedActivity(db, issueRows, bounds)).toEqual([
    { rowKey: "A", bucket: 3, count: 2 },
    { rowKey: "B", bucket: 2, count: 1 },
    { rowKey: "B", bucket: 3, count: 1 },
  ]);
  const rolledFrom = from + 2 * minute + 200;
  expect(readIndexedActivity(db, issueRows, { ...bounds, from: rolledFrom })).toEqual([
    { rowKey: "A", bucket: 0, count: 2 },
    { rowKey: "B", bucket: 0, count: 1 },
  ]);
  db.transaction(() => {
    db.run("DELETE FROM activity");
    publishActivityIndex(db, true);
  })();
  expect(readIndexedActivity(db, issueRows, bounds)).toEqual([]);
});

test("preserves points at and beyond the unsigned 32-bit offset limit", () => {
  using db = fixture();
  db.run(
    "INSERT INTO membership (rowKey, host, session_id) VALUES ('A', 'east', 'wide'), ('B', 'east', 'narrow')"
  );
  const limit = 0xffff_ffff;
  points(db, "east", "wide", from, from + limit, from + limit + 1);
  points(db, "east", "narrow", from, from + limit);
  db.transaction(() => publishActivityIndex(db, true))();

  const bounds = { from, to: from + limit + 2, bucket: limit, exclude: "missing" };
  const later = { ...bounds, from: from + limit + 1, bucket: 1 };
  // The service reads from points it loaded once; a direct read unpacks each row.
  for (const cache of [undefined, loadActivityPoints(db)]) {
    expect(readIndexedActivity(db, issueRows, bounds, cache)).toEqual([
      { rowKey: "A", bucket: 0, count: 1 },
      { rowKey: "A", bucket: 1, count: 1 },
      { rowKey: "B", bucket: 0, count: 1 },
      { rowKey: "B", bucket: 1, count: 1 },
    ]);
    expect(readIndexedActivity(db, issueRows, later, cache)).toEqual([
      { rowKey: "A", bucket: 0, count: 1 },
    ]);
  }
});

// Fails if a point outside a session's periods counts, if two periods of one session in one row
// count twice in a bucket, or if one row's periods limit another row.
test("counts a session once per row and bucket, from its points inside that row's periods", () => {
  using db = fixture();
  db.run(`INSERT INTO membership VALUES
    ('A', 'east', 'one', ${from + 10}, ${from + 20}),
    ('A', 'east', 'one', ${from + 40}, ${from + 2 * minute + 5}),
    ('A', 'east', 'one', ${from + 30}, ${from + 50}),
    ('B', 'east', 'one', ${from + 2 * minute}, ${from + 3 * minute}),
    ('C', 'east', 'one', ${from + 21}, ${from + 29})`);
  points(
    db,
    "east",
    "one",
    from + 15,
    from + 25,
    from + 45,
    from + minute + 1,
    from + 2 * minute + 4
  );
  db.transaction(() => publishActivityIndex(db, true))();
  const bounds = { from, to: from + 3 * minute, bucket: minute, exclude: "missing" };
  for (const cache of [undefined, loadActivityPoints(db)]) {
    expect(readIndexedActivity(db, issueRows, bounds, cache)).toEqual([
      { rowKey: "A", bucket: 0, count: 1 },
      { rowKey: "A", bucket: 1, count: 1 },
      { rowKey: "A", bucket: 2, count: 1 },
      { rowKey: "B", bucket: 2, count: 1 },
      { rowKey: "C", bucket: 0, count: 1 },
    ]);
    expect(readIndexedActivity(db, scopeTotal, bounds, cache)).toEqual([
      { rowKey: "", bucket: 0, count: 1 },
      { rowKey: "", bucket: 1, count: 1 },
      { rowKey: "", bucket: 2, count: 1 },
    ]);
    expect(
      readIndexedActivity(db, issueRows, { ...bounds, from: from + 26, bucket: 7 }, cache)
    ).toEqual([
      { rowKey: "A", bucket: 2, count: 1 },
      { rowKey: "A", bucket: 8567, count: 1 },
      { rowKey: "A", bucket: 17139, count: 1 },
      { rowKey: "B", bucket: 17139, count: 1 },
    ]);
  }
});
