/** The control for the reset: a table the reset is never told about.
 *
 *  `e2e/seed.ts` reads the tables it empties from the schema and keeps a short list of the ones
 *  it must not empty. This row holds it to the reading a list of names cannot give: a table
 *  nothing in `e2e/seed.ts` names, and nothing else reads, holds no row an earlier scenario
 *  wrote. It writes one marker row into that table, then runs the reset every row of this suite
 *  starts from (`resetDatabase`, the `freshDatabase` fixture of e2e/test.ts), and reads the table
 *  back empty, because the reset emptied a table no one had written down.
 *
 *  The write and the read are one row, and the reset between them is called here rather than
 *  left to the fixture between two rows. Two rows would have to run in order and on one stack,
 *  and the browser legs place each row of this suite on its own (`groupOf`,
 *  e2e/shard-reporter.ts), so no mode may hold two rows together.
 *
 *  The table is created here rather than in a migration because this harness has no schema of its
 *  own. Each stack's database carries the server's schema alone, applied at boot from
 *  `packages/envoy/internal/dispatch/store/migrations`, and a migration added there would ship a
 *  test's table to every production database. The create runs under `IF NOT EXISTS`, so a stack
 *  that already carries the table pays one statement that changes nothing.
 *
 *  The row drives no browser, and it stands on a named exemption in `e2e/no-browser-rows.ts`:
 *  what it reads is the reset every row of this suite starts from (`resetDatabase`), which it
 *  runs itself and which no other layer runs.
 *
 *  @stack real
 *  The row stays on the real stack for the reason its exemption in e2e/no-browser-rows.ts gives:
 *  its claim is `resetDatabase()` itself, which empties a table of the database the harness's real
 *  Dispatch migrated that no list names.
 */

import { sql } from "./psql";
import { resetDatabase } from "./seed";
import { expect, test } from "./test";

/** The control table: no foreign key, no trigger, and no reader but this row. A table whose
 *  foreign key points at a named table can be emptied by a walk over those keys; this table must
 *  be emptied with nobody naming it, so it carries no column that points at another table. */
const createControlTable = `CREATE TABLE IF NOT EXISTS reset_control_marker (
  id bigserial PRIMARY KEY,
  written_by text NOT NULL
)`;

/** The number of rows the control table holds now. */
const markerRows = `SELECT count(*) FROM reset_control_marker`;

test("the reset empties a table nothing names, after a row wrote a marker into it", async () => {
  await sql(
    createControlTable,
    `INSERT INTO reset_control_marker (written_by) VALUES ('the row that writes the marker')`
  );
  expect(Number(await sql(markerRows))).toBe(1);

  await resetDatabase();

  expect(Number(await sql(markerRows))).toBe(0);
});
