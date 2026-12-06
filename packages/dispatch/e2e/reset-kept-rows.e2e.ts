/** The reset keeps the one row of each table that a migration seeds and the server reads as one
 *  row.
 *
 *  A migration inserts the one row of each of the tables below, once, when it runs, and nothing
 *  inserts it again. The server reads each as exactly one row: a fill's place, a sweep's cursor or
 *  the embedder's token count. The reset empties every ordinary table of `public` that `keptTables`
 *  (`e2e/seed.ts`) does not name, so a table of this shape that `keptTables` does not name has no
 *  row after the first reset, and the next server process that reads it finds none.
 *
 *  This row runs the reset that every row of this suite starts from, and reads how many rows each
 *  table holds. It drives no browser, and it stands on a named exemption in
 *  `e2e/no-browser-rows.ts`: what it reads is that reset, which no other layer runs.
 *
 *  @stack real
 *  The row stays on the real stack for the reason its exemption in e2e/no-browser-rows.ts gives:
 *  its claim is `resetDatabase()` itself and the rows it keeps, in the database the harness's real
 *  Dispatch migrated.
 */

import { sql } from "./psql";
import { resetDatabase } from "./seed";
import { expect, test } from "./test";

/** The tables whose one row a migration inserts and the server reads as exactly one row. */
const oneRowTables = [
  "document_search_backfill",
  "embeddings_project_key_backfill",
  "embeddings_rate_limit",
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
