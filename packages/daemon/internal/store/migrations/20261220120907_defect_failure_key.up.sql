-- A defect the workflow core records from a fail of a task's work on main keeps the key of that
-- failure: the issue, its generation, the task, the task's own pull request and the task's head on
-- main. Every later fail of the same work at that head links to that defect and writes none
-- (record.Postgres.PutKeyedDefect). A row of an older release holds no key (null), and the unique
-- index leaves such rows out, so the release before reads and writes defects as it did.
--
-- begin;
-- drop index if exists defects_failure_key;
-- alter table defects drop column if exists failure_key;
-- delete from schema_version where version = 20261220120907;
-- commit;

alter table defects add column failure_key text check (failure_key is null or failure_key <> '');

create unique index defects_failure_key on defects (issue, failure_key) where failure_key is not null;
