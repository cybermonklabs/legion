-- Stop every daemon sharing the database before running the way back. An earlier daemon cannot
-- deliver goal timer rows or goal-check notices, so remove those rows before restarting it.
--
-- begin;
-- delete from outbox where kind = 'goal_check_due' or (kind = 'notice' and payload->>'kind' = 'goal-check');
-- drop table goal_checks;
-- drop index outbox_pause_due;
-- create index outbox_pause_due on outbox (project, next_at)
--   where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
--                  'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message',
--                  'check_wake', 'check_look', 'check_bound', 'wait_due')
--      or (kind = 'supervise' and payload->>'op' = 'start');
-- delete from schema_version where version = 20261224080503;
-- commit;

create table goal_checks (
  issue text primary key references issues(key) on delete cascade,
  project text not null,
  opening text not null,
  generation bigint not null,
  opened_at timestamptz not null,
  due_at timestamptz not null
);
create index goal_checks_project on goal_checks (project);
create trigger goal_checks_tree_fence after insert or update or delete on goal_checks
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger goal_checks_truncate_fence before truncate on goal_checks
  for each statement execute function legion_tree_fence();

drop index outbox_pause_due;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message',
                 'check_wake', 'check_look', 'check_bound', 'wait_due', 'goal_check_due')
     or (kind = 'supervise' and payload->>'op' = 'start');
