-- A generated retrospective serves a verified close by its Dispatch assignment, not by
-- whichever worker process happened to be alive when the daemon applied the close.
--
-- Stop the daemons sharing this store before removing the new association and its timers.
-- The rollback preserves report, launch, and verified close records.
--
-- begin;
-- delete from outbox where kind = 'native_retro_exit_check';
-- delete from outbox where kind = 'linger_close' and payload ? 'retroCloseAt';
-- delete from outbox where kind = 'supervise' and payload ? 'retroCloseAt';
-- alter table pending_task_deliveries drop column if exists retro_close_at, drop column if exists retro_wake_binding;
-- alter table task_agent_launches drop column if exists retro_exited_at, drop column if exists retro_exit_observed_at,
--   drop column if exists retro_finding_until, drop column if exists retro_finding_close_at;
-- drop table if exists native_retros_at_close;
-- delete from schema_version where version = 20270102004629;
-- commit;
alter table pending_task_deliveries add column retro_close_at timestamptz, add column retro_wake_binding uuid;
alter table task_agent_launches add column retro_exited_at timestamptz,
  add column retro_exit_observed_at timestamptz, add column retro_finding_until timestamptz,
  add column retro_finding_close_at timestamptz;

create table native_retros_at_close (
  issue text not null references issues(key) on delete cascade,
  closed_at timestamptz not null,
  task_key text not null,
  attempt uuid not null,
  team_run uuid not null,
  architect text not null,
  session text not null,
  primary key (issue, closed_at, attempt)
);

create trigger native_retros_at_close_tree_fence after insert or update or delete on native_retros_at_close
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger native_retros_at_close_truncate_fence before truncate on native_retros_at_close
  for each statement execute function legion_tree_fence();
