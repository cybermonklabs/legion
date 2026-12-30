-- 20261217002142_task_heads_read_again.up.sql — each unfinished task's own head is read once more.
--
-- plan_tasks.joined_inputs holds, at a task's joined head, what an ancestry read of that head
-- found, with the key head:<task> naming the head that read covered. A release before this one
-- wrote a read's answer by adding it to the inputs the task's pass had carried to that head, so a
-- row can hold head:<task> at its joined head beside an input that read did not find. This release
-- counts coverage at a task's head only where head:<task> names it, and would finish such a task on
-- the input its read did not find. So this migration drops head:<task> from the joined inputs of
-- every task that is not done: the daemon reads each such head once more and keeps that read's
-- answer alone. A done task's row is read no more and keeps its key, and every other key stays. A
-- store that has no joined_inputs yet (20261206214137_task_attestations adds it) holds no marker,
-- and the migration changes nothing there. It also forgets every read fact this release applied
-- (processed_events of source outbox whose key begins task-head-read:): on a roll forward after its
-- way back, a marker it drops may have been written by such a read, and the same read asked again
-- would carry the same key and be dropped as its duplicate, so the head would never be read. On a
-- first upgrade there are none, and every marker it drops is the release before's.
--
-- The way back, the paragraph below, run with the daemon stopped, drops the key read:<task> from
-- every task's joined inputs and deletes this migration's version row. This release writes that
-- key beside a read's answer, a digest of the inputs the read compared; the release before reads
-- every key of the joined inputs but head:<task> and attestation: keys as an input head, and would
-- ask GitHub to compare the digest as a commit. Every other key stays. A roll forward drops again
-- the markers the release before writes in between, and forgets the read facts again, so each such
-- head is read once more. The markers this migration dropped are not written back: the release
-- before takes such a task's head for one no read has covered yet.
--
-- update plan_tasks set joined_inputs = joined_inputs - ('read:' || task) where joined_inputs ? ('read:' || task);
-- delete from schema_version where version = 20261217002142;
do $$ begin
  if exists (select 1 from information_schema.columns
      where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'joined_inputs') then
    update plan_tasks set joined_inputs = joined_inputs - ('head:' || task)
    where state <> 'done' and joined_inputs ? ('head:' || task);
  end if;
end $$;
delete from processed_events where source = 'outbox' and event_id like 'task-head-read:%';
