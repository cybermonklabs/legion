/** The table where retirement fixtures keep the builds a reset restores. */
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
