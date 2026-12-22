-- 20261222035102_worker_send_backs.up.sql — a move back is kept until the prompt that starts the
-- work again is recorded, so the worker lane records it once as a send_back.
--
-- worker_send_backs holds one move back of a task: the role that sent it (sender), its phases and
-- its reason, written in the move's transaction (record.RememberSendBack). The step the move asks
-- for can wait for its agent or for children before it starts, and its prompt can be composed
-- again before it is sent, so the move waits here until the start binds it to what carries its
-- prompt (worker and entry): a worker's start binds the worker role and the entry the start raised
-- (record.BindSendBack), and the owner's acceptance binds the owner's role and the run its
-- owner-step tells (record.BindOwnerSendBack). The transaction that records that prompt takes it
-- (record.TakeSendBack): a worker's first prompt of the entry, or the listener's acceptance of the
-- owner-step.
--
-- The release before this one cannot decode a queued worker_event row that carries a notice or a
-- send_back (record.WorkerEvent.validate refuses an unknown kind), and reads no row of this table.
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped and before the release before starts, through PGPASSFILE=<pgpass file> psql
-- '<postgres_url>' -X -v ON_ERROR_STOP=1. It deletes the queued worker_event rows that carry a
-- notice or a send_back, records of deliveries that were made, not the deliveries; every other row
-- of the outbox, a worker_event row of a kind the release before knows among them, stays queued as
-- it was. It drops the table, whose moves no prompt of the release before records, and deletes
-- this migration's version row, so the roll forward makes the table again, empty.
--
-- begin;
-- delete from outbox where kind = 'worker_event' and
--     (payload @> '{"events":[{"kind":"notice"}]}' or payload @> '{"events":[{"kind":"send_back"}]}');
-- drop table if exists worker_send_backs;
-- delete from schema_version where version = 20261222035102;
-- commit;
create table worker_send_backs (
    issue text not null references issues(key) on delete cascade,
    generation bigint not null,
    task text not null,
    worker text not null,
    entry bigint not null default 0,
    sender text not null,
    from_phase text not null,
    to_phase text not null,
    reason text not null,
    primary key (issue, generation, task, worker)
);
