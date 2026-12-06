/** @stack real
 *  The reset keeps the one row of each table that a migration seeds and the server reads as one
 *  row.
 *
 *  A migration inserts the one row of each of the tables below, once, when it runs, and nothing
 *  inserts it again. The server reads each as exactly one row: a fill's place, a sweep's cursor or
 *  the embedder's token count. The reset empties every ordinary table of `public` that `keptTables`
 *  (`e2e/seed.ts`) does not name, so a table of this shape that `keptTables` does not name has no
 *  row after the first reset, and the next server process that reads it finds none.
 *
 *  One of those rows names a place in the event log the reset restarts: the suggestion sweep's
 *  cursor, the highest event id a pass has judged by, above which alone a pass reads
 *  (`judgeSuggestionPage`, packages/envoy/internal/dispatch/api/suggestion_outcomes.go). Left
 *  where an earlier row moved it, the cursor would pass over every event of the next row below
 *  that id, so the reset writes it back to the null its migration seeded (`rewrites`,
 *  `e2e/seed.ts`). This row writes a project and an issue through the API, as a row's seeds do,
 *  and moves the cursor to the issue's newest event itself: the sweep's own passes start at least
 *  a minute apart (`suggestionOutcomeSchedule`), longer than a row waits. After the reset the
 *  cursor reads null, or 0: a pass that runs between the reset and the read finds the null, which
 *  is the first pass on a database, and moves the cursor to the highest event id the emptied log
 *  holds, which that pass reads as 0 when the log holds none (`startSuggestionCursor`). A cursor
 *  the reset did not write back still names the issue's event, whose id is 1 or more.
 *
 *  This row runs the reset that every row of this suite starts from, and reads how many rows each
 *  table holds and where the cursor stands. It drives no browser, and it stands on a named
 *  exemption in `e2e/no-browser-rows.ts`: what it reads is that reset, which no other layer runs.
 */

import { createIssue, createProject } from "./api";
import { sql } from "./psql";
import { resetDatabase, sqlLiteral } from "./seed";
import { expect, test } from "./test";

/** The tables whose one row a migration inserts and the server reads as exactly one row. */
const oneRowTables = [
  "document_search_backfill",
  "embeddings_project_key_backfill",
  "embeddings_rate_limit",
  "issue_resolved_fill",
  "priority_members_fields_fill",
  "priority_members_fill",
  "search_items_fill",
  "suggestion_outcome_cursor",
];

/** The suggestion sweep's cursor as text, `null` while it names no event. */
const cursorRead = `SELECT coalesce(event_id::text, 'null') FROM suggestion_outcome_cursor`;

test("the reset keeps the one row of each table a migration seeds and the server reads as one row", async () => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "The sweep's cursor" });
  const newest = await sql(`SELECT max(id) FROM events WHERE issue_key = ${sqlLiteral(key)}`);
  expect(Number(newest), "the id of the issue's newest event").toBeGreaterThan(0);
  await sql(`UPDATE suggestion_outcome_cursor SET event_id = ${Number(newest)}`);
  const before = await sql(cursorRead);
  expect(before, "the cursor before the reset, at the issue's newest event").toBe(newest);

  await resetDatabase();

  const counts = await sql(
    `SELECT string_agg(name || '=' || held, ',' ORDER BY ordinal) FROM (${oneRowTables
      .map(
        (table, ordinal) =>
          `SELECT ${ordinal} AS ordinal, '${table}' AS name, (SELECT count(*) FROM ${table}) AS held`
      )
      .join(" UNION ALL ")}) counted`
  );
  expect(counts, "the rows each table holds after the reset").toBe(
    oneRowTables.map((table) => `${table}=1`).join(",")
  );
  const after = await sql(cursorRead);
  expect(after, "the cursor after the reset, null or 0").toMatch(/^(null|0)$/);
});
