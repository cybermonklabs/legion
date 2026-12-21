-- Keep a backward move until the final prompt is recorded. The destination step can wait
-- for its agent or for children before it raises an entry, and the prompt can be re-rendered
-- with newer news after the entry is raised.
--
-- Stop the daemons before rolling back. The previous release cannot decode pending notices
-- or send-backs on the worker lane; discard those telemetry rows, not the deliveries they record.
--
-- begin;
-- delete from outbox where kind = 'worker_event' and
--     (payload @> '{"events":[{"kind":"notice"}]}' or payload @> '{"events":[{"kind":"send_back"}]}');
-- drop table if exists worker_send_backs;
-- delete from schema_version where version = 20261221171129;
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
