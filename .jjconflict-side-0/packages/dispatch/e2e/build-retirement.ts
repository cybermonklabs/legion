/** The table `retireTheServedBuild` and `retireTheStoppedBuild` keep the dashboard_builds values
 *  they change in until a reset puts them back (`restoreRetiredBuildsBlock`): each kept build's
 *  entry chunk, first start, last start and last time live. A table in the stack's database rather
 *  than values in the row's memory, so a row that times out, or whose worker dies, before its
 *  `finally` still leaves them where the next row's reset reads them, in whichever worker it runs;
 *  and a build is written into it only when it is not there yet, so a retry that retires the build
 *  again keeps the values the build had before the first retire, not the retired ones. */
export const retiredBuildsTable = "e2e_retired_builds";

/** PL/pgSQL that puts back every dashboard_builds value a retire changed and drops the table that
 *  kept them, where there is one. A last start or a last time live written since the retire is
 *  newer than the one kept, and stays: a process started again writes its build's last start, a
 *  process that stopped its last time live, and neither ever moves back. Every reset runs it
 *  (`resetDatabaseOnce`), and a row that retired a build runs it again in its `finally`
 *  (`restoreRetiredBuilds`). */
export const restoreRetiredBuildsBlock = `
        IF to_regclass('public.${retiredBuildsTable}') IS NOT NULL THEN
          UPDATE dashboard_builds b SET entry = kept.entry, first_started_at = kept.first_started_at,
              last_started_at = greatest(b.last_started_at, kept.last_started_at),
              last_live_at = greatest(b.last_live_at, kept.last_live_at)
            FROM ${retiredBuildsTable} kept WHERE b.build = kept.build;
          DROP TABLE ${retiredBuildsTable};
        END IF;`;
