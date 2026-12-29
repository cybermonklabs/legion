-- 20261222175304_task_progress_owed.up.sql
--
-- The issues whose stored task count (issues.tasks_done, tasks_total and tasks_version) may not be
-- this build's count of their primary document's latest version: a row each time a writer owes an
-- issue, so one issue can hold several. The task progress loop of every process (docs.Service.
-- RunTaskProgressReconciliation) reads the rows grouped by issue, in the order of each issue's
-- first row, counts each issue whose count is still drift (docs.TaskProgressDrift), and deletes the
-- rows it read of an issue under that issue's owner lock, in the transaction that writes its count,
-- or once it finds the count current or the issue gone; a row of an issue it could not take, and a
-- row that committed after it read, stay. Its writers: the deferred triggers that owe an issue at
-- the commit of a version or of an issue whose count does not name the latest version
-- (task_progress_owe, 20261222175306 to 20261222175308), the migration that owes the drift standing
-- before them (20261222175309), and the loop's own step that owes each issue a stamp of another rule
-- vouches for.
--
-- No key of the table is the issue's and no foreign key names issues, so an owe takes no lock that
-- another writer waits on: two transactions that owe two issues in opposite order never wait on each
-- other's uncommitted row, as two inserts of one unique key do, and an owe takes no KEY SHARE lock on
-- the issue's row, which would wait on a writer that holds it FOR UPDATE. The index on (issue_key,
-- id) serves the owing step's test of whether an issue is owed already.
--
-- The rows are data like the counts they describe, so a restore restores them, ids included, with
-- those counts and stamps, and leaves owed what was owed and settled what was settled. The release
-- before reads and writes none of it and boots and writes over the schema this leaves, so an image
-- rollback needs no down migration. The migration makes a table and its index, and locks no other
-- table.
create table task_progress_owed (
  id bigint generated always as identity primary key,
  issue_key text not null,
  owed_at timestamptz not null default now()
);
create index task_progress_owed_issue_key on task_progress_owed (issue_key, id);
