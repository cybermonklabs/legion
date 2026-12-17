-- 20261217090540_backlog_save_removed.up.sql — a move to backlog saves nothing.
--
-- A move to backlog is a person saying stop now (row 30 of the 2026-12-15 design of
-- dispatch://INFRA-3570, option (a)): it cuts the issue's running turns off, ends its agents'
-- sessions and gives its slot back at once. Nothing is saved to origin first, so the pause keeps
-- the move's moment alone (issues.backlog_paused_at), and the save's columns go: when it saved,
-- when its pod's close gave the slot back, why its work was not yet safe, the heads it pushed and
-- the generation whose saved work a launch restored. Every turn's end pushes, so what a cut turn
-- had not pushed is the most a pause loses.
--
-- A pause that stood mid-save under the release before stands here with its moment kept: its
-- sessions end and its slot comes back at its next pass. No running deployment upgrades through
-- this file (each project moves to this release on a fresh database), and the upgrade test seeds
-- a paused, saved row in the release before's shape.
--
-- Run the way back with every daemon sharing the database stopped, in its place among the ways back
-- the store's recorded application order determines ("The ways back a rollback runs" in
-- docs/kubernetes.md). It puts the columns back empty: a pause then reads as one whose save has
-- still to succeed, which the release before saves again.
--
-- begin;
-- alter table issues add column backlog_saved_at timestamptz;
-- alter table issues add constraint issues_backlog_saved_paused
--   check (backlog_saved_at is null or backlog_paused_at is not null);
-- alter table issues add column backlog_released_at timestamptz;
-- alter table issues add constraint issues_backlog_released_saved
--   check (backlog_released_at is null or backlog_saved_at is not null);
-- alter table issues add column backlog_save_failure text not null default '';
-- alter table issues add column backlog_saved_heads text[] not null default '{}';
-- alter table issues add column saved_work_generation bigint not null default 0
--   check (saved_work_generation >= 0);
-- delete from schema_version where version = 20261217090540;
-- commit;
alter table issues drop column backlog_released_at;
alter table issues drop column backlog_saved_at;
alter table issues drop column backlog_save_failure;
alter table issues drop column backlog_saved_heads;
alter table issues drop column saved_work_generation;
