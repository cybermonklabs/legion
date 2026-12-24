-- The older daemon does not read this table and can run with it in place. Way back, with all
-- daemons sharing the database stopped, discards the pending tmux stops:
--
-- begin;
-- drop table if exists pending_tmux_stops;
-- delete from schema_version where version = 20261223011826;
-- commit;
create table pending_tmux_stops (
    enrollment_id text primary key,
    project text not null,
    locator jsonb not null
);
