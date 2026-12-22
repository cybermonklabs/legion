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
-- A fail of an attestation keeps the receipt of what the return of it did (returned_for,
-- record.Attestation.ReturnedFor), which the settle reads to tell a rejection that returned an
-- input from fail evidence a request for changes on GitHub wrote beside a report that returned
-- nothing (core/workflow's returnedFailure). It carries the identity of the fail it answers, the
-- row's entry and join attempt as they stood, the answer itself, and the gap of the input the fail
-- names as the writer left it (record.Receipt, "<entry>:<attempt>:returned:<gap>" or
-- "<entry>:<attempt>:none:<gap>"). The gap is plan_tasks.pass less plan_tasks.pass_shadow
-- (record.PlanTask.PassGap): this release raises pass_shadow in every statement that raises pass,
-- by the same amount, so no write of this release moves the gap, and a return of this release, of
-- any attester or of a restart, leaves every receipt standing. The release before names no
-- pass_shadow: its write of pass moves the gap, and so does its return of an input through a row
-- this release wrote, which leaves the row and its receipt as they stand. A daemon of the release
-- before also writes another entry, attempt and report over the row and keeps the receipt. A
-- reader takes a receipt whose identity is not the row's and the input's gap now as no record, as
-- it takes the null on every row the release before wrote, and reads such a row by the rule of
-- that release, where the fail evidence alone counts. The release before names no returned_for:
-- its insert leaves it null, and its update leaves it as it stands. A task row the release before
-- adds takes pass_shadow 0, whose gap is its pass, and only a later write of pass alone moves it.
--
-- begin;
-- alter table if exists plan_tasks drop column if exists pass_shadow;
-- alter table phases drop column if exists failed_tasks_report;
-- alter table phases drop column if exists failed_tasks;
-- drop index if exists defects_failure_key;
-- alter table if exists task_attestations drop column if exists returned_for;
-- alter table defects drop column if exists failure_key;
-- delete from schema_version where version = 20261222010428;
-- commit;

alter table defects add column failure_key text check (failure_key is null or failure_key <> '');

create unique index defects_failure_key on defects (issue, failure_key) where failure_key is not null;

alter table phases add column failed_tasks text[];

alter table phases add column failed_tasks_report text;

alter table task_attestations add column returned_for text;

alter table plan_tasks add column pass_shadow integer not null default 0;