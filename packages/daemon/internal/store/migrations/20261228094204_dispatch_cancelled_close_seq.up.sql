-- 20261228094204_dispatch_cancelled_close_seq.up.sql — the copy of Dispatch's issues
-- (dispatch_issues) keeps, for each issue, the Dispatch sequence at which its cancellation closed it
-- (cancelled_close_seq).
--
-- Dispatch's listing and its events carry cancelled_close_seq (dispatch/wire.go, intake/decode.go),
-- and the copy writes it with the issue's status, at the status's own sequence
-- (record.Postgres.PutDispatchIssue). 0 is an issue no cancellation closed. A done issue frees the
-- issues it blocks only when no cancellation closed it (blockers.Row.completedByClose).
--
-- The release before names each column it writes and none of this one, so it runs beside the column:
-- its insert takes the default 0, and its update of a status keeps the value the row held. A status it
-- writes can then stand beside a value of an older status: an issue its cancellation closed, then
-- reopened and done in Dispatch while the release before ran, would read as cancelled once this
-- release runs again. So the way back keeps the column and its values and deletes this migration's
-- version row, and the next upgrade runs this file again. That run finds the column, keeps it, and
-- marks each project that has rows for a refill (dispatch_issue_refills, as
-- 20261120055717_dispatch_issue_value_sequences marks them): that project's first boot on this
-- release writes each row again from the listing it reads, the status and cancelled_close_seq
-- together. A first upgrade finds no column and marks nothing. Run the way back with every daemon of
-- the database stopped, before the earlier image is pinned. internal/store's
-- TestTheCancelledCloseSeqWayBackKeepsTheColumnAndItsUpgradeRefills runs it.
--
-- 11ee4647 first stamped this file 20261226170908, which sorted below 20261227120818_refusal_keys, so
-- the file was restamped. A store migrated by a build of the branch at the first stamp holds the
-- column, so this file runs over it as it runs after the way back: it keeps the column and its values
-- and marks each project that has rows for a refill.
--
-- alter table dispatch_issues add column if not exists way_back_fault bigint;
-- delete from schema_version where version = 20261228094204;
insert into dispatch_issue_refills (project)
  select distinct project from dispatch_issues
  where project <> '' and exists (select from information_schema.columns where table_schema = current_schema()
    and table_name = 'dispatch_issues' and column_name = 'cancelled_close_seq')
  on conflict (project) do update set refilled_at = null;
alter table dispatch_issues add column if not exists cancelled_close_seq bigint not null default 0;
