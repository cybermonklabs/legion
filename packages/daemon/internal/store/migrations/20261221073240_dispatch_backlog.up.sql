-- Dispatch tells the daemon whether an issue has an ancestor in backlog.
-- backlog_at fences the stop effect; backlog_stopped records that its claims and pod ended.
-- The way back removes pending stop effects before an earlier release reads their payload.
-- begin;
-- delete from outbox where kind = 'issue_suspend' and payload ? 'backlogAt';
-- alter table issues drop column if exists backlog_stopped, drop column if exists backlog_at,
--   drop column if exists ancestor_in_backlog;
-- delete from schema_version where version = 20261221073240;
-- commit;

alter table issues
  add column ancestor_in_backlog boolean not null default false,
  add column backlog_at timestamptz,
  add column backlog_stopped boolean not null default false;
