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

test("the live recorder refuses relations outside its inline fixtures", () => {
  for (const sql of [
    "SELECT * FROM transcripts.unknown",
    "SELECT * FROM loads",
    "SELECT * FROM numbers(5)",
    "SELECT * FROM (SELECT * FROM `system`.`query_log`)",
    "SELECT * FROM transcripts.loads FINAL, loads",
    "SELECT * FROM (SELECT * FROM transcripts.loads), loads",
    "SELECT 1 IN loads",
  ]) {
    expect(() => fixtureQuery(sql, [])).toThrow("synthetic fixture");
  }
});
