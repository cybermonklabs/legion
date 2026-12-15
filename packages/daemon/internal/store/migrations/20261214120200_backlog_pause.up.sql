-- 20261214120200_backlog_pause.up.sql — a move to backlog pauses an issue at its generation.
--
-- backlog_paused_at is the move; backlog_saved_at is when every working copy's unsaved work was on
-- origin under the branches legion-saved/<KEY>/<copy> and its claims stopped, null while the save
-- has still to succeed; backlog_released_at is when the close of its pod found nothing unsaved and
-- gave its admission slot back, null until then, while the issue keeps that slot;
-- backlog_save_failure is why the pause's work is not yet safe. backlog_saved_heads are the
-- working-copy commits the save pushed, which origin then holds, so the last read of the pod
-- leaves them out.
-- saved_work_generation is the generation whose working copies the last save pushed, which a
-- launch of the issue at that generation restores. No row is converted: every project moves to
-- this release paused, and no issue stands paused before it.
--
-- Run the way back with every daemon sharing the database stopped, in its place among the ways back
-- the store's recorded application order determines ("The ways back a rollback runs" in
-- docs/kubernetes.md). An issue a pause holds is then in backlog with its claims stopped, and a todo
-- under the earlier release enters it at a new generation; its saved work stays on origin.
--
-- begin;
-- alter table issues drop column if exists saved_work_generation;
-- alter table issues drop column if exists backlog_saved_heads;
-- alter table issues drop column if exists backlog_save_failure;
-- alter table issues drop column if exists backlog_released_at;
-- alter table issues drop column if exists backlog_saved_at;
-- alter table issues drop column if exists backlog_paused_at;
-- delete from schema_version where version = 20261214120200;
-- commit;
alter table issues add column backlog_paused_at timestamptz;
alter table issues add column backlog_saved_at timestamptz;
alter table issues add constraint issues_backlog_saved_paused
  check (backlog_saved_at is null or backlog_paused_at is not null);
alter table issues add column backlog_released_at timestamptz;
alter table issues add constraint issues_backlog_released_saved
  check (backlog_released_at is null or backlog_saved_at is not null);
alter table issues add column backlog_save_failure text not null default '';
alter table issues add column backlog_saved_heads text[] not null default '{}';
alter table issues add column saved_work_generation bigint not null default 0
  check (saved_work_generation >= 0);
