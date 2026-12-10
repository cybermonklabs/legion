-- 20261202161332_published_controller_notices.up.sql — the daemon keeps each notice it publishes
-- to its project's controller, so the controller reads it back by the key its delivery names.
--
-- A controller notice reaches the controller over Envoy as a hint that names the outbox key it was
-- published under (record.OutboxKey), and the listener stamps a publish that names no source
-- session `agent`, the daemon's as much as any session's, so the hint proves nothing. The
-- controller shows its session only the notice the daemon answers for that key to the controller's
-- grant (`POST /legion/v1/controller/notice`). The outbox row is gone once it is published
-- (record.Postgres.FinishOutbox), so that answer is read here.
--
-- One row is one controller notice the daemon published or is publishing: id is its outbox row's
-- id, the key's number, project the Dispatch project key of the daemon that publishes it
-- (config.Config.Project), issue the row's issue, the project key for a notice of no one issue,
-- and payload the notice as the publish carries it, with `origin`, `class` and `key`. One
-- transaction writes a row: the outbox's controllerNotice, before each publish of the notice, so a
-- delivery is never read before its row is there, and published_at is the moment of the newest
-- publish. The same transaction deletes the project's rows published more than 72 hours before
-- (store.PublishedControllerNoticeRetention), Envoy's stream's own retention, past which no
-- delivery names the key. The read (store.PublishedControllerNotice) takes a row of the daemon's
-- own project within that retention and no other, so no controller reads another project's notice.
--
-- The migration adds a table and changes none that an earlier release reads. The release before
-- names the table in no statement, but a store it boots on is the store it migrated, so the way
-- back below drops the table and deletes this migration's version row. Its rows are notices of at
-- most 72 hours that the release before never reads, so the drop loses nothing that release
-- uses, and the roll forward creates the table again, empty: a controller that reads back a notice
-- published before the rollback gets no answer for its key, as it gets none past the retention.
--
-- The way back below is one transaction, and each of its statements runs again with no error.
-- Run it with every daemon of the database stopped, in a rollback to a release that does not hold
-- this migration, after the way back of 20261205230000_launch_profile, which the same release
-- adds, and before the ways back of every earlier release, 20261206031656_next_change_follows_repo,
-- then 20261204192929_pull_requests_by_repository_and_number, then 20261208143936_step_commits,
-- then 20261207052802_status_write_ids' conversion for each project that rolls back, then
-- 20261206053940_sign_off_wake, then 20261203182606_release_suspends_claims,
-- 20261203182604_pod_resume_claim and 20261203131223_step_suspension_and_delivery_agent first,
-- since this release is newer than them all and a rollback runs the newest release's ways
-- back first, whatever their stamps.
--
-- begin;
-- drop table if exists published_controller_notices;
-- delete from schema_version where version = 20261202161332;
-- commit;
create table published_controller_notices (
  id bigint primary key check (id > 0),
  project text not null,
  issue text not null,
  payload jsonb not null check (jsonb_typeof(payload) = 'object'),
  published_at timestamptz not null
);
create index published_controller_notices_project_published_at
  on published_controller_notices (project, published_at);
