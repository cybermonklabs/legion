import { expect, test } from "bun:test";
import { queries } from "./queries";
import {
  fixtureQuery,
  verifyChangeSelection,
  verifyCutGuard,
  verifyIssueChanges,
  verifyIssueParents,
  verifyIssueTreeAuthorizationSql,
  verifyNamedMembers,
  verifyNamedMergeTitleParser,
  verifyNamedSessionReads,
  verifyRecoveryResets,
  verifyRevisionChanges,
  verifySessionMetadataAtCut,
  verifyVisibleProjects,
} from "./sql-controls";
import { type Recording, replaySql, runSqlWorkload, sqlCut } from "./sql-workload";

const recordingsFile = new URL("./testdata/recorded-sql.json", import.meta.url);

async function recordings(): Promise<Recording[]> {
  const file = Bun.file(recordingsFile);
  expect(await file.exists(), "the real ClickHouse fixture run must be recorded").toBe(true);
  return file.json();
}

test("replays exact ClickHouse responses without widening issue or experiment scopes", async () => {
  const replay = replaySql(await recordings());
  await verifyIssueTreeAuthorizationSql(replay.read);
  await runSqlWorkload(replay.read);
  await verifyNamedSessionReads(replay.read);
  await verifyNamedMergeTitleParser(replay.read);
  await verifyRecoveryResets(replay.read);
  await verifyIssueChanges(replay.read);
  await verifyIssueParents(replay.read);
  await verifyVisibleProjects(replay.read);
  await verifyChangeSelection(replay.read);
  await verifyRevisionChanges(replay.read);
  await verifyNamedMembers(replay.read);
  await verifySessionMetadataAtCut(replay.read);
  await verifyCutGuard(replay.read);
  replay.assertUsed();
});

test("the classifier change read names each session a store write may have moved since the kept answers, and answers null when it cannot bound them", async () => {
  await verifyRevisionChanges(replaySql(await recordings()).read);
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
  expect(() =>
    fixtureQuery("/* named session merge receipts */\nSELECT * FROM private_sessions", [])
  ).toThrow("fixture");
  expect(() =>
    fixtureQuery("/* named session merge receipts */\nSELECT 1 SETTINGS readonly = 0", [])
  ).toThrow("fixture");
  expect(() => fixtureQuery("/* unknown */\nSELECT 1", [])).toThrow("fixture");
});

test("the recorder binds only the fixed legacy host and root", () => {
  const sql = "SELECT {legacyHost:String}, {legacyRoot:String}";
  expect(
    fixtureQuery(sql, [
      ["legacyHost", "fixture-legacy"],
      ["legacyRoot", "/fixture/legacy-trials"],
    ])
  ).toBe("SELECT CAST('fixture-legacy', 'String'), CAST('/fixture/legacy-trials', 'String')");
  expect(() =>
    fixtureQuery(sql, [
      ["legacyHost", "other-host"],
      ["legacyRoot", "/fixture/legacy-trials"],
    ])
  ).toThrow("fixture");
  expect(() =>
    fixtureQuery(sql, [
      ["legacyHost", "fixture-legacy"],
      ["legacyRoot", "/fixture/other-root"],
    ])
  ).toThrow("fixture");
  expect(() =>
    fixtureQuery("SELECT {other:String}", [["other", "/fixture/legacy-trials"]])
  ).toThrow("fixture");
});
