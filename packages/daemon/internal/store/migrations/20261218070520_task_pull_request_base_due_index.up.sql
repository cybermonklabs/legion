-- outbox_project_kind_due, the partial index of the outbox's rows by project, kind and due time,
-- names its kinds as SQL literals: the lifecycle lane's and the core-point lane's
-- (20261217003149). This adds the lifecycle lane's new kind, task_pull_request_base: the move of a
-- task's open pull request onto the base it reads once a task it needs merged by itself
-- (record.TaskPullRequestBase), which runs beside the closes of task pull requests (record's
-- projectKindDueKinds names the kinds the predicate holds).
-- Run the way back with every daemon sharing the database stopped, in its place among the ways
-- back the store's recorded application order determines. It deletes the queued rows of the kind,
-- which the release before does not know, restores the predicate of 20261217003149 and removes this
-- version so a roll forward adds the kind again. A dependent's pull request a deleted row would have
-- moved stays on its need's branch.
--
-- begin;
-- delete from outbox where kind = 'task_pull_request_base';
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in (
--     'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
--     'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
--     'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due',
--     'core_point'
--   );
-- delete from schema_version where version = 20261218070520;
-- commit;
drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
    'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
    'task_pull_request_base', 'task_copy_remove', 'check_wake', 'check_look', 'check_bound',
    'retro_bound', 'wait_due', 'core_point'
  );
