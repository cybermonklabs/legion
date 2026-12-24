-- 20261224031758_task_preparation_removed.up.sql — remove the daemon's task preparation rows.
--
-- 20261224031636 retagged pending ancestry reads as task_attestation_read. Leave those rows
-- untouched. The heads checkpoint lived in the deleted writer rows, not in a separate table.
-- Keep the 'join' wait and its attempt legal so the workflow can recover tasks that were waiting.
-- A task whose plan has no implementer to prepare its branch keeps its rows here: the workflow
-- adds the implementer when such a task first starts or its plan is carried into a new run, and
-- stops a task whose saved start waited for a join, since no other role joins its inputs.
--
-- Run the way back with every daemon sharing this database stopped. It restores the previous
-- due index. It does not requeue deleted writes or retag the ancestry reads: the preceding release
-- already understands task_attestation_read.
--
-- begin;
-- drop index outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_branch', 'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261224031758;
-- commit;

delete from outbox where kind = 'task_branch';

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
