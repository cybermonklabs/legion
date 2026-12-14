-- Keep a delivery's prompt reason, and the sessions a release suspended until it is recorded.
-- A release before this migration does not publish worker events.
--
-- The sessions are rows of their own, issue_release_worker_sessions, not a column of the release's
-- mark: the claim write that keeps a session (store's queueClaimWorker) runs inside a pause's stop,
-- which locks the mark for share and then takes the issue's pause lock (internal/daemon's
-- projectPause.stopTx). Updating the mark's row there let two stops of one pod's roles deadlock
-- (SQLSTATE 40P01); inserting a row here locks the mark only for key share, which a share lock does
-- not refuse. A row goes with its mark (on delete cascade).
--
-- begin;
-- drop table if exists issue_release_worker_sessions;
-- alter table pending_task_deliveries drop column if exists prompt_reason;
-- delete from schema_version where version = 20261212200228;
-- commit;
alter table pending_task_deliveries add column prompt_reason text not null default '';
create table issue_release_worker_sessions (
  issue_release_id bigint not null references issue_releases (id) on delete cascade,
  claim text not null,
  role text not null,
  session text not null,
  primary key (issue_release_id, claim)
);
