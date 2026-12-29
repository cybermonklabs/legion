-- 20261209152803_issue_task_progress_rules.up.sql
--
-- One row per issue whose stored task count (issues.tasks_done, tasks_total and tasks_version) a
-- writer of this release wrote: the issue's key, the version of its primary document the count
-- was read from (counted_version), and the rule the count was read by (rule,
-- docs.TaskProgressRule). A stored count is current only while its issue's row names the issue's
-- tasks_version and the rule this build reads by, beside the older test that tasks_version is the
-- latest version of the primary document (docs.TaskProgressDrift). So a count an earlier build
-- wrote, which writes no row here, a count whose row names an earlier version, and a count read by
-- an earlier rule are each counted again by the reconciliation
-- (docs.Service.RunTaskProgressReconciliation), whether or not tasks_version already names the
-- latest version.
--
-- Its writers, each in the one statement that writes the count, in a transaction that holds the
-- issue's owner lock: the count every version write of this release records in the version's own
-- transaction (docs' recordTaskProgressStatement), and the reconciliation's publish (docs'
-- taskProgressPublish). Its reader is docs.TaskProgressDrift, through the key, which the
-- reconciliation and the issue read at a cut (api's tasksAtTheCutStatement) both read;
-- asof.MachineryTables says why a read at a cut reads the table as it is now.
--
-- It has no foreign key, no trigger and no backfill, and the migration alters no existing table,
-- so it takes no lock on issues. A row of an issue key that nothing holds vouches for nothing: the
-- normal operations take no issue key twice, and the browser suite's reset, which takes keys
-- again, empties the table (packages/dispatch/e2e/reset.ts). The release before reads and writes
-- none of it and boots and writes over the schema this leaves, so an image rollback needs no down
-- migration. It reads, refuses and rewrites no existing row.
create table issue_task_progress_rules (
  issue_key text primary key,
  -- A version number, as artifact_versions.number and issues.tasks_version are, both integer,
  -- and compared with them.
  -- squawk-ignore prefer-bigint-over-int
  counted_version integer not null,
  rule text not null
);
