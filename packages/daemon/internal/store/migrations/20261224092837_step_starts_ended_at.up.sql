-- 20261224092837_step_starts_ended_at.up.sql — the moment each run of a step ended, on the
-- engine's clock. The release before this one never names the column. Stop every daemon sharing
-- the database before running the way back.
--
-- begin;
-- alter table step_starts drop column if exists ended_at;
-- delete from schema_version where version = 20261224092837;
-- commit;
alter table step_starts add column ended_at timestamptz;
