-- The ids of the worker events the daemon queued, so a write it makes again queues no second row.
--
-- A claim's machine writes a prompt's result again when its write failed, and a write whose commit
-- reply was lost may have committed. The result carries an id that each of its writes repeats; the
-- transaction that queues it on the outbox inserts the id here first and queues nothing when the id
-- is already here. A row outlives the outbox row it guarded, which the outbox deletes once it is
-- published. The worker lane's tick deletes rows older than seven days; a machine writes an owed
-- result again for at most a day (supervise.MaxOwedWorkerEventAge), so no row is deleted while its
-- result can still be written.
--
-- It carries no way back: a release before this one reads and writes no worker_event_ids table, so
-- a rollback leaves the table standing.
create table worker_event_ids (
  id text primary key,
  written_at timestamptz not null default now()
);
create index worker_event_ids_written_at on worker_event_ids (written_at);
