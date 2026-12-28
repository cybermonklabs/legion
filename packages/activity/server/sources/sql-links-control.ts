import assert from "node:assert/strict";
import { queries } from "./queries";

const args = Bun.argv.slice(2);
const [cutoff, completeProject, incompleteProject] = args;
assert(
  args.length === 3 && cutoff && completeProject && incompleteProject,
  "Usage: bun sql-links-control.ts <UTC cutoff> <complete project> <incomplete project>"
);
assert(
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{3})?Z$/.test(cutoff),
  "The cutoff must be an ISO 8601 UTC timestamp ending in Z."
);
const to = Date.parse(cutoff);
const cutoffWithMilliseconds = cutoff.replace(/(T\d{2}:\d{2}:\d{2})Z$/, "$1.000Z");
assert(
  Number.isFinite(to) && new Date(to).toISOString() === cutoffWithMilliseconds,
  "The cutoff must be a valid date and time."
);
const projectKey = /^[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*$/;
assert(
  projectKey.test(completeProject) && projectKey.test(incompleteProject),
  "Both projects must be uppercase project keys."
);
assert.notEqual(completeProject, incompleteProject, "Choose two distinct projects.");
const from = to - 24 * 60 * 60 * 1000;
const parameters = { from, to, observedAt: to, issueKeys: "[]" };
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
    WHERE scope IN ('all', '${completeProject}', '${incompleteProject}')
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
const result = output.stdout.toString().trim();
assert(result, "Link control: the query returned no rows.");
const rows = result.split("\n").map((line) => JSON.parse(line));
assert.deepEqual(
  rows.map((row) => row.scope),
  [completeProject, incompleteProject, "all"].sort()
);
for (const row of rows) {
  assert(row.indexed > 0, `${row.scope}: the reference enumerated no links.`);
  if (row.scope === completeProject) {
    assert.equal(
      row.snapshotsOnlyMissing,
      0,
      `${row.scope}: every linked issue in this cut has a snapshot.`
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
