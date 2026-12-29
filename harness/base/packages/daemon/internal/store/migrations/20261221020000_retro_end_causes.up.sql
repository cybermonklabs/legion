-- A retro beside the merge ends whenever its task leaves its merge, and its row names what took the
-- task out (record.RetroEndCause): 'return', the merger's move back out of merging (workflow's
-- transition); 'restart', the start again of the task stopped at its merge, at a person's todo or a
-- later version of the plan, whether it starts or waits for a need (workflow's startAtFirstStep);
-- and 'merge_moved', a later version of the plan that moves the merge away from the task, by
-- removing it or by making another task need it (workflow's writeVersion). The refusal of a late
-- report names that end (record.RunRetro.EndedHow), so it names no merger where none sent the work
-- back. This migration widens run_retros_ended_by_check (last written by
-- 20261201090000_run_retro_beside_merge) to admit 'restart' and 'merge_moved'; no row changes.
--
-- Its way back reads each row ended by one of the two causes as ended by the merger's return, the
-- one cause of a move out of the merge the release before knows (it wrote 'return' for the start
-- again of a task stopped at its merge), and narrows the check again.
--
-- begin;
-- update run_retros set ended_by = 'return' where ended_by in ('restart', 'merge_moved');
-- alter table run_retros drop constraint if exists run_retros_ended_by_check;
-- alter table run_retros add constraint run_retros_ended_by_check
--   check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change'));
-- delete from schema_version where version = 20261221020000;
-- commit;
alter table run_retros drop constraint if exists run_retros_ended_by_check;
alter table run_retros add constraint run_retros_ended_by_check
  check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change', 'restart', 'merge_moved'));
