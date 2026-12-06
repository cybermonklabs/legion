/** The reset keeps the one row of each table that a migration seeds and the server reads as one
 *  row.
 *
 *  A migration inserts the one row of each of the tables below, once, when it runs, and nothing
 *  inserts it again. The server reads each as exactly one row: a fill's place, a sweep's cursor or
 *  the embedder's token count. The reset empties every ordinary table of `public` that `keptTables`
 *  (`e2e/seed.ts`) does not name, so a table of this shape that `keptTables` does not name has no
 *  row after the first reset, and the next server process that reads it finds none.
 *
 *  The first row runs the reset that every row of this suite starts from, and reads how many rows
 *  each table holds. The second sets the suggestion sweep's cursor where an earlier scenario's
 *  sweep would leave it, runs the reset, and reads the cursor back as its migration seeded it
 *  (`rewrites` in `e2e/seed.ts`). Neither drives a browser, and each stands on a named exemption in
 *  `e2e/no-browser-rows.ts`: what it reads is that reset, which no other layer runs.
 *
 *  @stack real
 *  The rows stay on the real stack for the reason their exemptions in e2e/no-browser-rows.ts give:
 *  their claim is `resetDatabase()` itself and the rows it keeps, in the database the harness's
 *  real Dispatch migrated.
 */

import { sql } from "./psql";
import { resetDatabase } from "./seed";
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

test("the reset keeps the one row of each table a migration seeds and the server reads as one row", async () => {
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
});

test("the reset writes the suggestion sweep's cursor back to the null its migration seeded", async () => {
  // Where a sweep of an earlier scenario would leave it: past an event id that the next
  // scenario's events, whose sequence the reset restarts, reach only after many writes.
  await sql("UPDATE suggestion_outcome_cursor SET event_id = 42");
  await resetDatabase();

  const cursor = await sql(
    "SELECT coalesce(event_id::text, 'null') FROM suggestion_outcome_cursor"
  );
  expect(cursor, "the sweep's cursor after the reset").toBe("null");
});
