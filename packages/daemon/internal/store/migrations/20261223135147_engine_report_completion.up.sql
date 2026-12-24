-- Way back, with every daemon sharing this database stopped: remove the local
-- marks that tell the daemon to end workers after credited reports. Settle
-- outstanding worker completions and back up the database first.
--
-- begin;
-- drop index if exists session_attempts_completed;
-- alter table if exists session_attempts drop column if exists completed_at;
-- delete from schema_version where version = 20261223135147;
-- commit;

alter table session_attempts add column completed_at timestamptz;

create index session_attempts_completed on session_attempts (completed_at)
    where state in ('wanted', 'starting', 'running', 'waiting') and completed_at is not null;
