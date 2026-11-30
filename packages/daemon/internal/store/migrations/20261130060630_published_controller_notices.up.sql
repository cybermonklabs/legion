-- 20261130060630_published_controller_notices.up.sql — the daemon keeps each notice it publishes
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
-- statement writes a row: the outbox's controllerNotice, before each publish of the notice, so a
-- delivery is never read before its row is there, and published_at is the moment of the newest
-- publish. The same statement deletes the project's rows published more than 72 hours before
-- (store.PublishedControllerNoticeRetention), Envoy's stream's own retention, past which no
-- delivery names the key. The read (store.PublishedControllerNotice) takes a row of the daemon's
-- own project within that retention and no other, so no controller reads another project's notice.
--
-- The migration adds a table and changes none that an earlier release reads. A rollback leaves the
-- table in place, and the release before names it in no statement, so no statement is owed on the
-- way back and this header carries none.
create table published_controller_notices (
  id bigint primary key check (id > 0),
  project text not null,
  issue text not null,
  payload jsonb not null check (jsonb_typeof(payload) = 'object'),
  published_at timestamptz not null
);
create index published_controller_notices_project_published_at
  on published_controller_notices (project, published_at);
