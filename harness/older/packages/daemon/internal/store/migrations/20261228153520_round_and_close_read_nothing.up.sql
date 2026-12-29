-- 20261228153520_round_and_close_read_nothing.up.sql — the daemon queues no workspace check.
--
-- A left pod's close queues its stops and its suspension itself, and no act queues a workspace
-- check (outbox kind issue_bundle) any more, so outbox_project_kind_due loses that kind, as
-- record's lifecycleIndexKinds does. The migration changes only the index. The tables an earlier
-- daemon reads and writes for its read (idle_release_declines, workspace_release_confirmations,
-- workspace_no_reader_observations, issue_pod_disks) stay, because each project's daemon upgrades on
-- its own. Each daemon of this release settles its own project's queued checks and workspace
-- notices, its held streaks and the read fields of its replacement records at boot
-- (store.RetireObsoleteWorkAtBoot), before its outbox starts.
--
-- The release before cannot decode an end_session row that names its pod (podUid), which this
-- release queues, so the way back refuses to run while one is queued. Run it with every daemon of
-- the database stopped, after the steps of docs/rollbacks/20261228153520_round_and_close_read_nothing.md.
-- It puts back the earlier predicate of outbox_project_kind_due and deletes this migration's version
-- row; the retired rows, hold streaks and record fields do not come back.
--
-- begin;
-- do $check$
-- begin
--   if exists (select 1 from outbox where kind = 'supervise' and payload->>'op' = 'end_session' and payload ? 'podUid') then
--     raise exception 'Finish pod-fenced end_session rows before rollback. The earlier daemon cannot read them.';
--   end if;
-- end $check$;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point');
-- delete from schema_version where version = 20261228153520;
-- commit;
drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point');
