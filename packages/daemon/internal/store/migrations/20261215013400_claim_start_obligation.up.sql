-- A pending launch keeps the exact workflow obligation that raised it across park and restart.
-- Rows from earlier releases hold no identity and must not be attributed to a guessed episode.
-- The previous release neither reads nor clears this column. Before rolling back, stop the daemons
-- and clear the column; otherwise a launch that release changes may retain a stale identity.
-- The way back, run with the daemons stopped in one transaction, is:
-- begin;
-- alter table claims drop column if exists start_obligation;
-- delete from schema_version where version = 20261215013400;
-- commit;
alter table claims add column start_obligation jsonb not null default '{}'::jsonb;
