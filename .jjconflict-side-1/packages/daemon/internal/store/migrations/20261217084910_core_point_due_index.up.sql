-- outbox_project_kind_due, the partial index of the outbox's rows by project, kind and due time,
-- names its kinds as SQL literals: the lifecycle lane's (20261213032308). This adds the core-point
-- lane's one kind, core_point: each such row carries one point of an obligation the workflow core
-- keeps and is due at that point's time, so the index holds a project's due points beside its
-- lifecycle rows (record's projectKindDueKinds names the kinds the predicate holds).
-- Run the way back with every daemon sharing the database stopped, in its place among the ways
-- back the store's recorded application order determines. It restores the predicate of
-- 20261213032308 without changing queued rows and removes this version so a roll forward adds the
-- kind again.
--
-- begin;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in (
--     'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
--     'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
--     'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due'
--   );
-- delete from schema_version where version = 20261217084910;
-- commit;
drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
    'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
    'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due',
    'core_point'
  );
