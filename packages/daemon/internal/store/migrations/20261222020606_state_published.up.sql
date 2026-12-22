-- 20261222020606_state_published.up.sql — keep the highest state-lane sequence the outbox has
-- published for each project, for the tick the daemon publishes on its worker lane every five
-- minutes (record.Store.PublishedStateSeq). The row is raised in the transaction that finishes a
-- state message the listener took (record.Store.FinishStateRows), and never lowered, so a sequence
-- in flight, or one the listener refused and the outbox dropped, is never named, and a tick's
-- sequence never falls, across a restart of the daemon too.
--
-- The way back first deletes every queued tick: a release before this one knows no such kind, and
-- its worker lane would refuse the row.
--
-- begin;
-- delete from outbox where kind = 'worker_event' and payload @> '{"events":[{"kind":"tick"}]}';
-- drop table if exists state_published;
-- delete from schema_version where version = 20261222020606;
-- commit;
create table state_published (
    project text primary key,
    seq bigint not null check (seq >= 0)
);
