import { expect, test } from "bun:test";
import { queries } from "./queries";
import { fixtureQuery } from "./sql-controls";
import { type Recording, replaySql, runSqlWorkload, sqlCut } from "./sql-workload";

const recordingsFile = new URL("./testdata/recorded-sql.json", import.meta.url);

async function recordings(): Promise<Recording[]> {
  const file = Bun.file(recordingsFile);
  expect(await file.exists(), "the real ClickHouse fixture run must be recorded").toBe(true);
  return file.json();
}

test("publishes and reads the synthetic workload through the exact ClickHouse recordings", async () => {
  const replay = replaySql(await recordings());
  await runSqlWorkload(replay.read);
  replay.assertUsed();
});

test("refuses an unrecorded SQL text or parameter value", async () => {
  const replay = replaySql(await recordings());
  const params = Object.entries({
    to: String(sqlCut.to),
    observedAt: String(sqlCut.observedAt),
    issueKeys: "[]",
    from: String(sqlCut.from),
  });
  expect(() => replay.read(`${queries.members} `, params)).toThrow("Unrecorded SQL request");
  expect(() => replay.read(queries.members, [...params, ["extra", "1"]])).toThrow(
    "Unrecorded SQL request"
  );
  expect(() =>
    replay.read(
      queries.members,
      params.map(([key, value]) => [key, key === "issueKeys" ? "['UNRECORDED-1']" : value])
    )
  ).toThrow("Unrecorded SQL request");
  expect(replay.read(queries.members, params)).toContain('"sessionId":"same-id"');
});

test("the recorder's adapter refuses reads outside the inline synthetic relations", () => {
  expect(() => fixtureQuery("SELECT * FROM events.unknown_table", [])).toThrow("fixture");
  expect(() => fixtureQuery("SELECT * FROM private_sessions", [])).toThrow("fixture");
  expect(() => fixtureQuery("SELECT * FROM numbers(5)", [])).toThrow("fixture");
  expect(() => fixtureQuery("SELECT * FROM (SELECT * FROM `system`.`query_log`)", [])).toThrow(
    "fixture"
  );
  expect(() => fixtureQuery("SELECT * FROM events.issue_sessions, private_sessions", [])).toThrow(
    "fixture"
  );
  expect(() => fixtureQuery("SELECT 1 IN private_sessions", [])).toThrow("fixture");
});
