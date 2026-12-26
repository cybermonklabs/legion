-- 20261222161205_shared_return_reports_fence.up.sql — the write fence on shared_return_reports.
--
-- shared_return_reports (20261221102339) holds rows of one issue, by its issue column, so it takes
-- the two triggers the tree fence (20261222035058) gives every table of issue rows: an after-row
-- trigger of class issue over that column, and a BEFORE TRUNCATE trigger. No release before this
-- one writes the table, so making the triggers waits for no writer.
--
-- The way back drops both triggers and deletes this migration's version row; the release before
-- sets no fence and never reads the table. It runs twice with no error.
--
-- begin;
-- drop trigger if exists shared_return_reports_tree_fence on shared_return_reports;
-- drop trigger if exists shared_return_reports_truncate_fence on shared_return_reports;
-- delete from schema_version where version = 20261222161205;
-- commit;
create trigger shared_return_reports_tree_fence after insert or update or delete on shared_return_reports
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger shared_return_reports_truncate_fence before truncate on shared_return_reports
  for each statement execute function legion_tree_fence();
