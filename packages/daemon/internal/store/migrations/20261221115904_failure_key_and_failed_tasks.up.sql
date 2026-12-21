-- A defect the workflow core records from a fail of a task's work on main keeps the key of that
-- failure: the issue, its generation, the task, the task's own pull request and the task's head on
-- main. Every later fail of the same work at that head links to that defect and writes none
-- (record.Postgres.PutKeyedDefect). A row of an older release holds no key (null), and the unique
-- index leaves such rows out, so the release before reads and writes defects as it did.
--
-- A phases row keeps the tasks its accepted report named failed (record.PhaseRow.FailedTasks), so
-- a later fact reads the report's own names and not GitHub's failure evidence beside it: an empty
-- array for a report that named none, and null for a row that keeps no record of them, a row with
-- no report or one an older release wrote, which this release reads as that release did. The list
-- is kept under the report it belongs to (failed_tasks_report, record.PhaseRow.ReportStamp: the
-- report's record, that record's version and the commit it reported), since a daemon of the
-- release before writes a new report on the row and leaves the list and its stamp as they stand: a
-- reader of this release takes the list only where the stamp still names the row's report
-- (NamedFailedTasks), and reads the row as one of no record otherwise. The release before names
-- neither column: its insert leaves both null, and its update leaves them as they stand.
--
-- A fail of an attestation keeps the receipt of the return it made (returned_for,
-- record.Attestation.ReturnedFor), which the settle reads to tell a rejection that returned an
-- input from fail evidence a request for changes on GitHub wrote beside a report that returned
-- nothing (core/workflow's returnedFailure). It names the fail the return was of, the evidence
-- row's entry and join attempt as they stood (record.ReturnKey, "<entry>:<attempt>"), and is empty
-- on a fail that returned nothing, so a daemon of the release before, whose upsert writes another
-- entry, attempt and report over the row and keeps the receipt, leaves one that names the fail it
-- was of and no other. It is null on every row the release before wrote, which keeps no record of
-- a return: such a row reads by the rule of that release, where the fail evidence alone counts. The
-- release before names no returned_for: its insert leaves it null, and its update leaves it as it
-- stands.
--
-- begin;
-- alter table phases drop column if exists failed_tasks_report;
-- alter table phases drop column if exists failed_tasks;
-- drop index if exists defects_failure_key;
-- alter table task_attestations drop column if exists returned_for;
-- alter table defects drop column if exists failure_key;
-- delete from schema_version where version = 20261221115904;
-- commit;

alter table defects add column failure_key text check (failure_key is null or failure_key <> '');

create unique index defects_failure_key on defects (issue, failure_key) where failure_key is not null;

alter table phases add column failed_tasks text[];

alter table phases add column failed_tasks_report text;

alter table task_attestations add column returned_for text;