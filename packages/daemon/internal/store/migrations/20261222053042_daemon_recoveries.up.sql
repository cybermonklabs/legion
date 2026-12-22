-- Store the last recovery step per claim and case, and the two turn times
-- that distinguish recovery's next provider error from a new run of errors.
--
-- Way back: stop every daemon of the database before running these statements.
--
-- begin;
-- delete from outbox where kind = 'supervise' and payload->>'op' in ('compact', 'fresh_session');
-- update outbox set payload = payload - 'recoveryRestart' where kind = 'supervise' and payload->'recoveryRestart' = 'true'::jsonb;
-- delete from slots where recovery_restart > 0;
-- alter table slots drop column recovery_restart;
-- drop index if exists outbox_pause_due;
-- create index outbox_pause_due on outbox (project, next_at) where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message', 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message', 'check_wake', 'check_look', 'check_bound', 'wait_due') or (kind = 'supervise' and payload->>'op' = 'start');
-- drop trigger if exists recoveries_tree_fence on recoveries;
-- drop table recoveries;
-- alter table claims drop column provider_error_at, drop column clean_turn_at;
-- delete from schema_version where version = 20261222053042;
-- commit;

create table recoveries (
  claim text not null,
  recovery text not null,
  step smallint,
  op text,
  outcome text,
  refusal text not null default '',
  acting_launch bigint not null default 0,
  failed_launch bigint not null default 0,
  restart_row bigint not null default 0,
  queued_at timestamptz,
  ended_at timestamptz,
  told_at timestamptz,
  primary key (claim, recovery)
);
create trigger recoveries_tree_fence after insert or update or delete on recoveries
  for each row execute function legion_tree_fence('claim', 'claim');
create trigger recoveries_truncate_fence before truncate on recoveries
  for each statement execute function legion_tree_fence();
alter table claims add column provider_error_at timestamptz, add column clean_turn_at timestamptz;
alter table slots add column recovery_restart bigint not null default 0 check (recovery_restart >= 0);

drop index if exists outbox_pause_due;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message',
                 'check_wake', 'check_look', 'check_bound', 'wait_due')
     or (kind = 'supervise' and payload->>'op' in ('start', 'compact', 'fresh_session'));
