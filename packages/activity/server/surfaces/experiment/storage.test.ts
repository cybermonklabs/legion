import { expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { openModel } from "../../model";
import { migrations } from "./index";

const callTables = [
  "experiment_tool_hours",
  "experiment_tool_slices",
  "experiment_cost_hours",
  "experiment_cost_points",
  "experiment_read_window",
  "experiment_read_hosts",
  "experiment_held_call_hosts",
  "experiment_call_snapshot",
  "experiment_read_refusals",
];
const messageTables = [
  "experiment_message_sessions",
  "experiment_message_hours",
  "experiment_message_read",
];
const surfaceTables = [
  "surface_preparations",
  "surface_history_status",
  "surface_history_unverified",
  "surface_replica_reads",
  "replica_coverage_notices",
  "replica_pending_reads",
];

test("the migrations drop the old calls and message reads and keep other surfaces' rows", () => {
  const directory = mkdtempSync(join(tmpdir(), "experiment-migration-"));
  try {
    const path = join(directory, "activity.sqlite");
    const before = openModel(path, [
      ...migrations.filter(
        ({ id }) => id !== "experiment.no-calls.001" && id !== "experiment.no-messages.001"
      ),
      {
        id: "experiment.009",
        sql: `
          CREATE TABLE experiment_message_sessions (
            host TEXT NOT NULL, session_id TEXT NOT NULL, read_from INTEGER NOT NULL,
            untimed INTEGER NOT NULL CHECK (untimed IN (0, 1)),
            PRIMARY KEY (host, session_id)
          ) WITHOUT ROWID, STRICT;
          CREATE TABLE experiment_message_hours (
            host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
            PRIMARY KEY (host, session_id, hour)
          ) WITHOUT ROWID, STRICT;
          CREATE INDEX experiment_message_hours_hour ON experiment_message_hours (hour);
          CREATE TABLE experiment_message_read (
            singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
            generation_id TEXT NOT NULL, observed_at INTEGER NOT NULL, through INTEGER NOT NULL
          ) STRICT;
        `,
      },
    ]);
    const { db } = before;
    db.run("INSERT INTO experiment_tool_hours VALUES ('box-1', 's-1', 0, 'bash', 5, 1, 0)");
    db.run("INSERT INTO experiment_tool_slices VALUES ('box-1', 's-1', 0, 'bash', '[]')");
    db.run("INSERT INTO experiment_cost_hours VALUES ('box-1', 's-1', 0, 0.5, 0)");
    db.run("INSERT INTO experiment_cost_points VALUES ('box-1', 's-1', 0, '[]')");
    db.run("INSERT INTO experiment_read_window VALUES (1, 0, 3600000, 3600000)");
    db.run("INSERT INTO experiment_read_hosts VALUES ('box-1')");
    db.run("INSERT INTO experiment_held_call_hosts VALUES ('box-1')");
    db.run("INSERT INTO experiment_call_snapshot VALUES ('g1', 3600000)");
    db.run("INSERT INTO experiment_read_refusals VALUES ('core', 'g1', 3600000, '[]')");
    db.run("INSERT INTO experiment_message_sessions VALUES ('box-1', 's-1', 0, 0)");
    db.run("INSERT INTO experiment_message_hours VALUES ('box-1', 's-1', 0)");
    db.run("INSERT INTO experiment_message_read VALUES (1, 'g1', 3600000, 3600000)");
    for (const surface of ["experiment", "experiment-messages", "pulls"]) {
      db.run("INSERT INTO surface_preparations VALUES (?, 'g1', 3600000, 0, NULL, NULL)", [
        surface,
      ]);
      db.run("INSERT INTO surface_history_status VALUES (?, 3600000, 0, NULL, NULL)", [surface]);
      db.run("INSERT INTO surface_history_unverified VALUES (?)", [surface]);
      db.run("INSERT INTO surface_replica_reads VALUES (?, 'g1')", [surface]);
      db.run("INSERT INTO replica_coverage_notices VALUES (?, 'transcripts.resets')", [surface]);
      db.run("INSERT INTO replica_pending_reads VALUES (?, 'transcripts.resets')", [surface]);
    }
    const surfaceRows = (reading: typeof db) =>
      surfaceTables.map((table) => [
        table,
        reading
          .query(`SELECT surface FROM ${table} ORDER BY surface`)
          .values()
          .map(([surface]) => surface),
      ]);
    const historyCoverage = (reading: typeof db) =>
      reading
        .query("SELECT source FROM coverage WHERE source LIKE '% history' ORDER BY source")
        .values()
        .map(([source]) => source);
    expect(surfaceRows(db)).toEqual(
      surfaceTables.map((table) => [table, ["experiment", "experiment-messages", "pulls"]])
    );
    expect(historyCoverage(db)).toEqual([
      "experiment history",
      "experiment-messages history",
      "pulls history",
    ]);
    before.close();

    const after = openModel(path, migrations);
    try {
      const tables = after.db
        .query("SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'experiment_%'")
        .values()
        .map(([name]) => name);
      expect(tables.filter((name) => callTables.includes(String(name)))).toEqual([]);
      expect(tables.filter((name) => messageTables.includes(String(name)))).toEqual([]);
      expect(tables).toContain("experiment_memberships");
      expect(surfaceRows(after.db)).toEqual(surfaceTables.map((table) => [table, ["pulls"]]));
      expect(historyCoverage(after.db)).toEqual(["pulls history"]);
    } finally {
      after.close();
    }
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});
