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
-- Take a database snapshot before the upgrade if retired outbox rows or hold history must stay
-- recoverable: the way back does not bring them back.
--
-- The release before cannot decode an end_session row that names its pod (podUid), which this
-- release queues, so the way back refuses to run while one is queued. Before the way back, let this
-- release finish every pending pod-fenced end_session row, and do not strip podUid from one: it
-- keeps the stop from affecting a different pod. This read lists the rows still pending:
--   select id, issue from outbox
--   where kind = 'supervise' and payload->>'op' = 'end_session' and payload ? 'podUid';
-- Then stop every daemon that writes to the database, and run the way back with
-- psql -X -v ON_ERROR_STOP=1 before the earlier daemon starts. Where more than one migration rolls
-- back, run their ways back newest first.
-- It puts back the earlier predicate of outbox_project_kind_due and deletes this migration's version
-- row. It keeps the queued stops and suspensions the earlier daemon can read. The retired checks
-- and notices, the removed replacement-record fields and the ended hold streaks do not come back.
-- The earlier daemon reads workspaces again after it starts.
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
