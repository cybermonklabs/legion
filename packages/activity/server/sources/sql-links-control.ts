import assert from "node:assert/strict";
import { queries } from "./queries";

const to = Date.parse("2026-12-23T21:00:15.895Z");
const from = to - 24 * 60 * 60 * 1000;
// The issue read with no previous refresh takes every event (`previous`, `previousTo` 0).
const parameters = {
  from,
  to,
  observedAt: to,
  issueKeys: "[]",
  previous: 0,
  previousTo: 0,
};
function bind(query: string) {
  return query.replace(/\{(\w+):([^}]+)\}/g, (_, key: keyof typeof parameters, type) => {
    assert(Object.hasOwn(parameters, key), `No pinned parameter for ${key}`);
    return `CAST(${parameters[key]}, '${type}')`;
  });
}

const sql = `WITH reference_links AS (
    SELECT issue_key AS issue, toString(host) AS host, session_id AS session
    FROM events.issue_sessions FINAL
    WHERE is_deleted = 0
      AND started_at < fromUnixTimestamp64Milli(${to}, 'UTC')
      AND (ended_at IS NULL OR ended_at > fromUnixTimestamp64Milli(${from}, 'UTC'))
      AND match(issue_key, '^[A-Z][A-Z0-9]*(-[A-Z0-9]+)*-[1-9][0-9]*$')
      AND host != ''
  ), source_links AS (
    SELECT m.issueKey AS issue, m.host AS host, m.sessionId AS session,
      coalesce(i.project, replaceRegexpOne(i.key, '-[0-9]+$', '')) AS project,
      i.hasSnapshot AS snapshot
    FROM (${bind(queries.members)}) AS m
    INNER JOIN (${bind(queries.issues)}) AS i ON i.key = m.issueKey
    -- The read returns the links the reader rejects (no host, an invalid key) for their counts.
    WHERE m.host != '' AND match(m.issueKey, '^[A-Z][A-Z0-9]*(-[A-Z0-9]+)*-[1-9][0-9]*$')
  ), keys AS (
    SELECT scope, issue, host, session, max(inIndex) AS wanted, max(inSource) AS held,
      max(snapshot) AS known
    FROM (
      SELECT arrayJoin(['all', extract(issue, '^(.*)-[1-9][0-9]*$')]) AS scope,
        issue, host, session, 1 AS inIndex, 0 AS inSource, false AS snapshot
      FROM reference_links
      UNION ALL
      SELECT arrayJoin(['all', project]), issue, host, session, 0, 1, snapshot FROM source_links
    )
    WHERE scope IN ('all', 'LINUX', 'VLX')
    GROUP BY scope, issue, host, session
  )
  SELECT scope, countIf(wanted = 1) AS indexed, countIf(held = 1) AS published,
    countIf(wanted = 1 AND held = 0) AS missing,
    countIf(wanted = 0 AND held = 1) AS extra,
    countIf(wanted = 1 AND (held = 0 OR NOT known)) AS snapshotsOnlyMissing
  FROM keys GROUP BY scope ORDER BY scope
  SETTINGS max_execution_time=10,max_memory_usage=1500000000,output_format_json_quote_64bit_integers=0`;

const output = Bun.spawnSync(["tq", "sql", "--format", "JSONEachRow", sql], {
  stdout: "pipe",
  stderr: "pipe",
  timeout: 25_000,
});
assert(output.success, `Pinned links: tq exited ${output.exitCode}. ${output.stderr.toString()}`);
const rows = output.stdout
  .toString()
  .trim()
  .split("\n")
  .map((line) => JSON.parse(line));
assert.deepEqual(
  rows.map((row) => row.scope),
  ["LINUX", "VLX", "all"]
);
for (const row of rows) {
  assert(row.indexed > 0, `${row.scope}: the reference enumerated no links.`);
  if (row.scope === "VLX") {
    assert.equal(
      row.snapshotsOnlyMissing,
      0,
      "VLX: every linked issue in this cut has a snapshot."
    );
  } else {
    assert(row.snapshotsOnlyMissing > 0, `${row.scope}: snapshots alone did not lose any links.`);
  }
  assert.equal(row.missing, 0, `${row.scope}: missing source links.`);
  assert.equal(row.extra, 0, `${row.scope}: extra source links.`);
  assert.equal(row.published, row.indexed, `${row.scope}: link counts differ.`);
  console.log(
    `${row.scope}: ${row.published}/${row.indexed} links, ${row.missing} missing, ${row.extra} extra; snapshots alone omit ${row.snapshotsOnlyMissing}.`
  );
}
