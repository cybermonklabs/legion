-- Index the uncertain-merge notice alongside the other rows a project pause holds.
-- To roll back, stop every daemon on the database. Keep queued merge_uncertain rows for the next daemon that can run them.
--
-- begin;
-- drop index if exists public.outbox_pause_due;
-- create index outbox_pause_due on public.outbox (project, next_at)
--   where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
--                  'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message', 'report_return',
--                  'check_wake', 'check_look', 'check_bound', 'wait_due', 'goal_check_due')
--      or (kind = 'supervise' and payload->>'op' = 'start');
-- delete from schema_version where version = 20270102092201;
-- commit;

drop index if exists public.outbox_pause_due;
create index outbox_pause_due on public.outbox (project, next_at)
  where kind in ('notice', 'merge_uncertain', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message', 'report_return',
                 'check_wake', 'check_look', 'check_bound', 'wait_due', 'goal_check_due')
     or (kind = 'supervise' and payload->>'op' = 'start');
