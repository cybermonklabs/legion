-- The lifecycle filter and pause-hold queries use SQL literals, so their partial indexes must
-- include every kind those predicates admit.
-- Run the way back with every daemon sharing the database stopped, in its place among the ways
-- back the store's recorded application order determines. It restores the previous predicates
-- without changing queued rows and removes this version so a roll forward expands them again.
--
-- begin;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in (
--     'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
--     'reparent_seed', 'issue_branch', 'task_branch', 'check_wake',
--     'check_look', 'check_bound', 'retro_bound'
--   );
-- drop index if exists outbox_pause_due;
-- create index outbox_pause_due on outbox (project, next_at)
--   where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
--                  'update_ask', 'merge_forward', 'merge_queue_removal', 'check_wake',
--                  'check_look', 'check_bound')
--      or (kind = 'supervise' and payload->>'op' = 'start');
-- delete from schema_version where version = 20261213032308;
-- commit;
drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
    'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
    'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due'
  );
drop index outbox_pause_due;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'check_wake',
                 'check_look', 'check_bound', 'wait_due')
     or (kind = 'supervise' and payload->>'op' = 'start');
