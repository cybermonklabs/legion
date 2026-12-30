-- The newest pull_request.finalized outcome of a merge decides whether it delivers a planned merge
-- (store.IssueBlockerDeliveryJoin): a later correction that judges the merge unprotected takes the
-- delivery back, so its waiters' admission and their delivery-rank inputs move as they move on a
-- protected outcome. The trigger of 20261227025657 queued the rank wake on a protected outcome
-- alone; this one queues it on every outcome and keeps the rest of its definition. An unprotected
-- outcome that corrects nothing queues a wake that moves no order.
--
-- `create or replace trigger` takes SHARE ROW EXCLUSIVE on events, which blocks the writers of
-- events for the catalog write and no reader, and reads no row. `drop trigger` would take ACCESS
-- EXCLUSIVE on events, a relation long reads hold (migration_locks_test.go's held list), so this
-- migration replaces the trigger instead of dropping it.
set local lock_timeout = '500ms';

create or replace trigger delivery_rank_finalization_inputs after insert on events
  for each row when (new.type = 'pull_request.finalized')
  execute function delivery_rank_queue_inputs();
