-- 20261202105859_task_numbers.up.sql — record task numbers, their delivery state, and the origin
-- of a queued start. Existing push deliveries stay unnumbered; the only fill marks a turn started
-- where confirmed_at is set. The outbox origin is a column, not a payload key.
--
-- There is no down file. Run the way back below in one psql session with ON_ERROR_STOP and every
-- daemon on the database stopped, before starting the earlier release. That release reads
-- never_registered instead of never_reconnected. The drops and version delete let a roll-forward
-- add the columns and fill turn_started from confirmed_at again.
--
-- begin;
-- update claims set failure_cause = 'never_registered' where failure_cause = 'never_reconnected';
-- update claims set pending_cause = 'never_registered' where pending_cause = 'never_reconnected';
-- alter table claims drop column if exists task_written;
-- alter table claims drop column if exists task_taken;
-- alter table claims drop column if exists task_finished;
-- alter table claims drop column if exists task_finished_session;
-- alter table claims drop column if exists task_seen_epoch;
-- alter table claims drop column if exists task_seen_revision;
-- alter table claims drop column if exists task_take_state;
-- alter table claims drop column if exists task_written_epoch;
-- alter table claims drop column if exists task_written_revision;
-- alter table pending_task_deliveries drop column if exists number;
-- alter table pending_task_deliveries drop column if exists origin;
-- alter table pending_task_deliveries drop column if exists taken_text;
-- alter table pending_task_deliveries drop column if exists turn_started;
-- alter table pending_task_deliveries drop column if exists take_told;
-- alter table outbox drop column if exists origin;
-- delete from schema_version where version = 20261202105859;
-- commit;
alter table claims add column task_written bigint not null default 0;
alter table claims add column task_taken bigint not null default 0;
alter table claims add column task_finished bigint not null default 0;
alter table claims add column task_finished_session text not null default '';
alter table claims add column task_seen_epoch text not null default '';
alter table claims add column task_seen_revision bigint not null default 0;
alter table claims add column task_take_state text not null default ''
  check (task_take_state in ('', 'made', 'accepted', 'refused'));
alter table claims add column task_written_epoch text not null default '';
alter table claims add column task_written_revision bigint not null default 0;
alter table pending_task_deliveries add column number bigint not null default 0;
alter table pending_task_deliveries add column origin text not null default '';
alter table pending_task_deliveries add column taken_text text not null default '';
alter table pending_task_deliveries add column turn_started boolean not null default false;
alter table pending_task_deliveries add column take_told text[] not null default '{}'
  check (take_told <@ array['abandoned', 'ended']);
alter table outbox add column origin text not null default '';

update pending_task_deliveries set turn_started = confirmed_at is not null;
