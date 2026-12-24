-- Keep a delivery's prompt reason, and the sessions a release suspended, for its record, while
-- its mark stands. A release before this migration does not publish worker events.
--
-- The sessions are rows of their own, issue_release_worker_sessions, not a column of the release's
-- mark: the claim write that keeps a session (store's queueClaimWorker) can run inside a pause's
-- stop, which locks the mark for share and then takes the issue's pause lock (internal/daemon's
-- projectPause.stopTx). An update of the mark's row there would deadlock two stops of one pod's
-- roles (SQLSTATE 40P01); inserting a row here locks the mark only for key share, which a share
-- lock does not refuse. A row goes with its mark (on delete cascade).
--
-- The way back first deletes every queued worker_event row, of every project, so the worker events
-- not yet published are lost. No release before this one knows the kind: none of its outbox lanes
-- lists it (record.LaneKinds), so a row kept would wait through the rollback, and the way back of
-- 20261207062440_drop_outbox_kinds, which runs after this one in a rollback past both, puts back a
-- foreign key that refuses such a row with SQLSTATE 23503.
--
-- begin;
-- delete from outbox where kind = 'worker_event';
-- drop table if exists issue_release_worker_sessions;
-- alter table pending_task_deliveries drop column if exists prompt_reason;
-- delete from schema_version where version = 20261222164726;
-- commit;
alter table pending_task_deliveries add column prompt_reason text not null default '';
create table issue_release_worker_sessions (
  issue_release_id bigint not null references issue_releases (id) on delete cascade,
  claim text not null,
  role text not null,
  session text not null,
  primary key (issue_release_id, claim)
);
