-- 20270101032400_drop_merge_bot_staging_prefix_index.up.sql: a built batch of the merge bot fills
-- merge_bot_staging_prefixes no more.
--
-- Only the check of a group of GitHub's merge queue read that table, and the merge bot lands without the queue. The table
-- and its rows stay for the migration that drops it.
--
-- A release that serves beside this schema writes the batch alone (RecordStagingBuild) and reads nothing of the trigger,
-- so it goes on as before.
--
-- drop trigger takes ACCESS EXCLUSIVE on merge_bot_stagings, for a change of the catalog alone. Open transactions can
-- delay that lock and queue later readers and writers behind it, so the wait ends after 500 ms and the runner tries again.
set local lock_timeout = '500ms';
drop trigger merge_bot_staging_prefix_index on public.merge_bot_stagings;
-- squawk-ignore ban-drop-function
drop function public.merge_bot_index_staging_prefixes();
