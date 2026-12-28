-- 20261228150216_gate_kinds_due_index.up.sql — outbox_project_kind_due loses the kinds gate_seed,
-- pending_basis_seed and reparent_seed, as record's projectKindDueKinds does. The daemon queues none of
-- them since the design gate went, and 20261225061823_design_gate_removed deleted every row of the three
-- kinds. That migration also wrote the predicate without them, but 20261225235356_unowned_release_removed
-- and 20261228080302_engine_timer_notices_dropped run after it and each write the predicate again from a
-- list that still names them. The outbox has no kind check, so no row changes.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends this
-- header, its last paragraph (migrations.WayBack). It puts back the predicate that
-- 20261228080302_engine_timer_notices_dropped wrote and deletes this migration's version row, so a roll
-- forward runs this file again. The release before queues no row of the three kinds either, so an index
-- that names them changes no read. Each statement runs again with no error.
--
-- begin;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261228150216;
-- commit;
drop index if exists outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle',
    'linger_close', 'workspace_remove',
    'task_attestation_read', 'check_wake', 'check_bound',
    'wait_due', 'core_point');
