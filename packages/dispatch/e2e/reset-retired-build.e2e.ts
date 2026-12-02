/** The reset puts back a served build that a row retired and never restored.
 *
 *  `retireTheServedBuild` (`e2e/seed.ts`) keeps the served build's own `dashboard_builds` values
 *  in a table of the stack's database, `e2e_retired_builds`, so that a row which times out, or
 *  whose worker dies, before its `finally` still leaves them for the next row's reset. Nothing in
 *  `e2e/seed.ts` keeps that table by name, so the reset, which empties every table it does not
 *  keep, would empty it too. The reset must read it first and put the values back, else the build
 *  stays retired for every later row on the stack: each page's live socket is closed as a retired
 *  build's (`retiredBuild`, `api/dashboard_builds.go`), and the rows that read a live feed fail.
 *
 *  This row is the row that never reached its `finally`: it retires the build, runs the reset
 *  every row of this suite starts from (`resetDatabase`), and reads the served build back as it
 *  was, with `e2e_retired_builds` gone. Against a reset that puts the values back only after its
 *  deletes, the last reads fail: the deletes empty the table first, and the build stays retired.
 *
 *  The row drives no browser, and it stands on a named exemption in `e2e/no-browser-rows.ts`:
 *  what it reads is the reset every row of this suite starts from, which it runs itself and which
 *  no other layer runs. Its own `finally` writes back the values it read before the retire, so a
 *  failure of the reset leaves no later row a retired build.
 */

import { sql } from "./psql";
import { resetDatabase, retireTheServedBuild, sqlLiteral } from "./seed";
import { expect, test } from "./test";

/** The builds this stack's live processes serve, as `retireTheServedBuild` selects them. */
const servedBuilds = `(SELECT dashboard_build FROM server_processes
  WHERE heartbeat_at > now() - interval '15 seconds')`;

/** Each served build's values that `retireTheServedBuild` changes, one line a build. */
const servedValues = `SELECT build || '|' || entry || '|' || first_started_at::text
  FROM dashboard_builds WHERE build IN ${servedBuilds} ORDER BY build`;

test("the reset puts back a build a row retired and never restored, though it empties every table it does not keep", async () => {
  const before = await sql(servedValues);
  expect(before, "the values of the one build this stack's live processes serve").toMatch(
    /^[^|\n]+\|\/assets\/index-[^/|]+\.js\|[^|\n]+$/
  );
  try {
    expect(await retireTheServedBuild(), "the builds this stack's live processes serve").toBe(1);
    expect(await sql(servedValues), "the served build, retired").toContain(
      "|/assets/index-retired-by-e2e.js|"
    );

    await resetDatabase();

    expect(await sql(servedValues), "the served build after the reset").toBe(before);
    expect(
      await sql("SELECT to_regclass('public.e2e_retired_builds') IS NULL"),
      "whether the reset dropped the table that kept the build's values"
    ).toBe("t");
  } finally {
    const [build, entry, firstStartedAt] = before.split("|");
    await sql(
      `UPDATE dashboard_builds SET entry = ${sqlLiteral(entry)}, first_started_at = ${sqlLiteral(firstStartedAt)}::timestamptz
        WHERE build = ${sqlLiteral(build)}`,
      "DROP TABLE IF EXISTS e2e_retired_builds"
    );
  }
});
