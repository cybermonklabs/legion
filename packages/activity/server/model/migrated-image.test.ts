import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { type Migration, migrate, migratedModelImage, openModel } from "./index";

const extra: Migration[] = [
  {
    id: "test-extra-001",
    sql: "CREATE TABLE extra_rows (id INTEGER PRIMARY KEY, note TEXT) STRICT",
  },
];

/** The main database's schema and migration records, in one order. */
function shape(db: Database) {
  return {
    schema: db
      .query("SELECT type, name, tbl_name, sql FROM main.sqlite_schema ORDER BY type, name")
      .all(),
    migrations: db.query("SELECT id FROM schema_migrations ORDER BY id").all(),
  };
}

/** The shape a new database has after it runs `migrations` itself. */
function migratedShape(migrations: readonly Migration[]) {
  const db = new Database(":memory:", { strict: true });
  try {
    db.exec("PRAGMA foreign_keys = ON");
    migrate(db, migrations);
    return shape(db);
  } finally {
    db.close();
  }
}

test("each in-memory model has the schema and migration records its own migrations give, for each list of migrations", () => {
  const withExtra = migratedShape(extra);
  const without = migratedShape([]);
  // The two lists differ, so a model that took the other list's database fails below.
  expect(withExtra.schema).not.toEqual(without.schema);
  for (const [migrations, expected] of [
    [extra, withExtra],
    [[], without],
    [extra, withExtra],
    [[], without],
  ] as const) {
    const model = openModel(":memory:", migrations);
    try {
      expect(shape(model.db)).toEqual(expected);
    } finally {
      model.close();
    }
  }
});

test("each in-memory model starts with none of the rows another in-memory model wrote", () => {
  const first = openModel(":memory:", extra);
  try {
    first.db.run("INSERT INTO extra_rows (note) VALUES ('written by the first model')");
    first.db.run("INSERT INTO refresh_times (took_ms) VALUES (1)");
    expect(first.db.query("SELECT count(*) AS n FROM extra_rows").get()).toEqual({ n: 1 });
  } finally {
    first.close();
  }
  const second = openModel(":memory:", extra);
  try {
    expect(second.db.query("SELECT count(*) AS n FROM extra_rows").get()).toEqual({ n: 0 });
    expect(second.db.query("SELECT count(*) AS n FROM refresh_times").get()).toEqual({ n: 0 });
  } finally {
    second.close();
  }
});

test("migratedModelImage gives each caller its own bytes of the migrated database", () => {
  const expected = migratedShape(extra);
  const changed = migratedModelImage(extra);
  changed.fill(0);
  const image = migratedModelImage(extra);
  const db = Database.deserialize(image, { strict: true });
  try {
    expect(shape(db)).toEqual(expected);
  } finally {
    db.close();
  }
  const model = openModel(":memory:", extra);
  try {
    expect(shape(model.db)).toEqual(expected);
  } finally {
    model.close();
  }
});
