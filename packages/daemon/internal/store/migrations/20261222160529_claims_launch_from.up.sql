-- 20261222160529_claims_launch_from.up.sql — the source of a claim's unfinished launch.
--
-- Existing rows and inserts by an older daemon take 'legacy', with no known start row. The old
-- writer omits both columns; it can run for another project on the same database. Only an
-- unfinished or owed launch uses that marker. A legacy launch must pass the issue check and
-- cannot start over a nonzero stop fence. The new writer supplies both values, with an empty
-- origin and row 0 when no launch is unfinished. The constant defaults need no backfill or index.
--
-- Run the way back with every daemon on the database stopped, before starting the earlier release,
-- in the recorded application order described in docs/kubernetes/the-ways-back-a-rollback-runs.md.
-- An older writer would otherwise keep a newer row's old launch provenance while changing its
-- launch. Dropping both columns means the next upgrade treats those attempts as legacy.
--
-- begin;
-- alter table claims drop column if exists launch_origin, drop column if exists launch_start_row;
-- delete from schema_version where version = 20261222160529;
-- commit;
alter table claims add column launch_origin text not null default 'legacy',
  add column launch_start_row bigint not null default 0;
