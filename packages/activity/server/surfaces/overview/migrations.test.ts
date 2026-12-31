import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { migrate } from "../../model";
import { migrations } from "./index";

const retired = "overview-deploys";
const surfaceTables = [
  "surface_preparations",
  "surface_history_status",
  "surface_history_unverified",
  "surface_replica_reads",
];

test("an upgraded read model loses the production placement tables and their preparation rows, and keeps the other surfaces' rows", () => {
  const db = new Database(":memory:");
  try {
    // The first production placement migration as an older writer applied it.
    migrate(db, [
      {
        id: "overview.deploys.001",
        sql: `CREATE TABLE overview_deploy_repo (repo TEXT PRIMARY KEY) STRICT;
          CREATE TABLE overview_deploy_discovery (repo TEXT PRIMARY KEY) STRICT;`,
      },
    ]);
    for (const surface of [retired, "overview"]) {
      db.run("INSERT INTO surface_preparations (surface, generation_id) VALUES (?, 'g1')", [
        surface,
      ]);
      db.run("INSERT INTO surface_history_status (surface, failed_waits) VALUES (?, 0)", [surface]);
      db.run("INSERT INTO surface_replica_reads (surface, generation_id) VALUES (?, 'g1')", [
        surface,
      ]);
    }
    db.run("INSERT INTO surface_history_unverified (surface) VALUES (?)", [retired]);
    const rows = () =>
      surfaceTables.map((table) =>
        db
          .query<{ surface: string }, []>(`SELECT surface FROM ${table} ORDER BY surface`)
          .all()
          .map(({ surface }) => surface)
      );
    expect(rows()).toEqual([["overview", retired], ["overview", retired], [retired], ["overview"]]);
    migrate(db, migrations);
    expect(
      db.query("SELECT name FROM sqlite_master WHERE name GLOB 'overview_deploy_*'").values()
    ).toEqual([]);
    expect(rows()).toEqual([["overview"], ["overview"], [], ["overview"]]);
  } finally {
    db.close();
  }
});
