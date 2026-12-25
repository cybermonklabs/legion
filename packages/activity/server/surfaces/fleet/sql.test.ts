import { expect, test } from "bun:test";
import { type Recording, replaySql } from "../../sources/sql-workload";
import { fixtureQuery } from "./sql-controls";
import { recordingsFile, runFleetSqlWorkload } from "./sql-workload";

test("reads full and delta Fleet transcripts through exact ClickHouse recordings", async () => {
  const file = Bun.file(recordingsFile);
  expect(await file.exists(), "the Fleet ClickHouse workload must be recorded").toBe(true);
  const recordings: Recording[] = await file.json();
  const replay = replaySql(recordings);
  await runFleetSqlWorkload(replay.read);
  replay.assertUsed();
});

test("the live recorder preserves the import query's null join setting", () => {
  const query = fixtureQuery(
    "SELECT * FROM transcripts.load_starts\nSETTINGS join_use_nulls = 1",
    []
  );
  expect(query).toContain("FROM (SELECT * FROM values(");
  expect(query).toEndWith("\nSETTINGS join_use_nulls = 1");
});

test("the live recorder refuses relations outside its inline fixtures", () => {
  for (const sql of [
    "SELECT * FROM transcripts.unknown",
    "SELECT * FROM loads",
    "SELECT * FROM numbers(5)",
    "SELECT * FROM (SELECT * FROM `system`.`query_log`)",
    "SELECT * FROM transcripts.loads FINAL, loads",
    "SELECT * FROM (SELECT * FROM transcripts.loads), loads",
    "SELECT 1 IN loads",
    "SELECT * FROM transcripts.loads SETTINGS join_use_nulls = 0",
    "SELECT * FROM transcripts.loads SETTINGS join_use_nulls = 1, max_threads = 2",
  ]) {
    expect(() => fixtureQuery(sql, [])).toThrow("synthetic fixture");
  }
});
