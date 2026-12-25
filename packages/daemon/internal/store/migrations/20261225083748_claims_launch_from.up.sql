-- 20261225083748_claims_launch_from.up.sql — the source of a claim's unfinished launch.
--
-- Run the way back with every daemon on the database stopped, before starting the earlier release,
-- in the recorded application order described in docs/kubernetes/the-ways-back-a-rollback-runs.md.
--
-- begin;
-- alter table claims drop column if exists launch_origin;
-- alter table claims drop column if exists launch_start_row;
-- delete from schema_version where version = 20261225083748;
-- commit;
alter table claims add column launch_origin text not null default '';
alter table claims add column launch_start_row bigint not null default 0;
