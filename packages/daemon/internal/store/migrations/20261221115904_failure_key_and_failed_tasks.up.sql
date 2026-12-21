-- A defect the workflow core records from a fail of a task's work on main keeps the key of that
-- failure: the issue, its generation, the task, the task's own pull request and the task's head on
-- main. Every later fail of the same work at that head links to that defect and writes none
-- (record.Postgres.PutKeyedDefect). A row of an older release holds no key (null), and the unique
-- index leaves such rows out, so the release before reads and writes defects as it did.
--
-- A phases row keeps the tasks its accepted report named failed (record.PhaseRow.FailedTasks), so
-- a later fact reads the report's own names and not GitHub's failure evidence beside it: an empty
-- array for a report that named none, and null for a row that keeps no record of them, a row with
-- no report or one an older release wrote, which this release reads as that release did. The
-- release before names no failed_tasks: its insert leaves it null, and its update leaves it as it
-- stands.
--
-- begin;
-- alter table phases drop column if exists failed_tasks;
-- drop index if exists defects_failure_key;
-- alter table defects drop column if exists failure_key;
-- delete from schema_version where version = 20261221115904;
-- commit;

alter table defects add column failure_key text check (failure_key is null or failure_key <> '');

create unique index defects_failure_key on defects (issue, failure_key) where failure_key is not null;

alter table phases add column failed_tasks text[];
