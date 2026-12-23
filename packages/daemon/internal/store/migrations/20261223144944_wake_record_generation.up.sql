-- Record the active wake boundary's generation, keep the superseded boundaries, and identify
-- the activation that each acknowledgement floor and failed wake belongs to.
-- Existing verified wake failures belong to generation one. Other failures use generation zero.
--
-- With every daemon on the database stopped, this way back restores the generation-one schema.
-- It refuses once a boundary has been superseded: an earlier daemon cannot use the generation
-- to reject a failed wake from before the restore. Keep this schema and use a release that
-- understands wake generations in that case.
--
-- begin;
-- lock table wake_trust, wake_trust_history in access exclusive mode;
-- do $$
-- begin
--     if exists (select 1 from wake_trust where record_generation > 1)
--         or exists (select 1 from wake_trust_history) then
--         raise exception 'a wake activation has been superseded; use a daemon release that supports wake record generations';
--     end if;
-- end $$;
-- drop table wake_trust_history;
-- alter table wake_trust drop column record_generation, drop column supersedes;
-- alter table wake_ack_floors drop column record_generation;
-- alter table intake_failures drop column wake_record_generation;
-- alter table intake_failures add unique (consumer, stream_seq, stored_at);
-- delete from schema_version where version = 20261223144944;
-- commit;
alter table wake_trust
    add column record_generation bigint not null default 1 check (record_generation > 0),
    add column supersedes jsonb;

create table wake_trust_history (
    project text not null,
    stream_id text not null,
    record_generation bigint not null check (record_generation > 0),
    boundary bigint not null check (boundary >= 0),
    private boolean not null,
    supersedes jsonb,
    superseded_at timestamptz not null default now(),
    primary key (project, stream_id, record_generation)
);

alter table wake_ack_floors
    add column record_generation bigint not null default 1 check (record_generation > 0);

alter table intake_failures
    add column wake_record_generation bigint not null default 0 check (wake_record_generation >= 0);

update intake_failures set wake_record_generation = 1 where wake_stream_id <> '';

alter table intake_failures
    drop constraint intake_failures_consumer_stream_seq_stored_at_key,
    add constraint intake_failures_activation_key
        unique (consumer, wake_stream_id, wake_record_generation, stream_seq, stored_at);
