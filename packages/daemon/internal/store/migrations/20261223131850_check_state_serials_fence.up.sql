-- 20261223131850_check_state_serials_fence.up.sql — the write fence on the two tables of check
-- states that 20261220145249_check_state_serials added.
--
-- check_state_serials holds one row for each issue and each serial the daemon applied, and
-- check_state_cursors the catch-up's cursor of an issue the store has no issues row of. Both hold
-- rows of one issue, by their issue column, as check_states and check_state_sets do, so each takes
-- the two triggers the tree fence (20261222035058) gives every table of issue rows: an after-row
-- trigger of class issue over that column, and a BEFORE TRUNCATE trigger. Under a tree fence, a
-- write of either table for an issue the store has no record of finds no tree and raises LGT01, as
-- a write of check_states for that issue does, and treelock.Next runs it again under the
-- exclusive barrier. No release before this one writes either table, so making the triggers waits
-- for no writer.
--
-- The way back drops the four triggers and deletes this migration's version row; the release
-- before knows neither table. A rollback runs it before the way back of
-- 20261220145249_check_state_serials, which drops both tables, and before that of the tree fence,
-- whose function the triggers call. It runs twice with no error.
--
-- begin;
-- drop trigger if exists check_state_serials_tree_fence on check_state_serials;
-- drop trigger if exists check_state_serials_truncate_fence on check_state_serials;
-- drop trigger if exists check_state_cursors_tree_fence on check_state_cursors;
-- drop trigger if exists check_state_cursors_truncate_fence on check_state_cursors;
-- delete from schema_version where version = 20261223131850;
-- commit;
create trigger check_state_serials_tree_fence after insert or update or delete on check_state_serials
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger check_state_serials_truncate_fence before truncate on check_state_serials
  for each statement execute function legion_tree_fence();
create trigger check_state_cursors_tree_fence after insert or update or delete on check_state_cursors
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger check_state_cursors_truncate_fence before truncate on check_state_cursors
  for each statement execute function legion_tree_fence();
