export const retiredBuildsTable = "e2e_retired_builds";

export const restoreRetiredBuildsBlock = `
        IF to_regclass('public.${retiredBuildsTable}') IS NOT NULL THEN
          UPDATE dashboard_builds b SET entry = kept.entry, first_started_at = kept.first_started_at,
              last_started_at = greatest(b.last_started_at, kept.last_started_at),
              last_live_at = greatest(b.last_live_at, kept.last_live_at)
            FROM ${retiredBuildsTable} kept WHERE b.build = kept.build;
          DROP TABLE ${retiredBuildsTable};
        END IF;`;
