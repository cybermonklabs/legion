-- Index due lifecycle rows by project and kind. The predicate matches
-- record.laneKinds[LaneLifecycle].
-- Run the way back with every daemon sharing the database stopped.
--
-- begin;
-- drop index if exists outbox_project_kind_due;
-- delete from schema_version where version = 20261211232919;
-- commit;
create index if not exists outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
    'reparent_seed', 'issue_branch', 'task_branch', 'check_wake',
    'check_look', 'check_bound', 'retro_bound'
  );
