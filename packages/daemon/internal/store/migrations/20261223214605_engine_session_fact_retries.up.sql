-- Way back, with every daemon sharing this database stopped: drop E4's
-- session-fact retry revisions and keyed-loss acknowledgments. Settle
-- outstanding session-fact sends and back up the database before rolling back.
-- Run this way back before dropping E1's session attempts.
--
-- begin;
-- drop table if exists engine_session_fact_revisions;
-- alter table if exists session_attempts
--     drop column if exists keyed_loss_generation,
--     drop column if exists keyed_loss_recorded;
-- delete from schema_version where version = 20261223214605;
-- commit;

alter table session_attempts
    add column keyed_loss_generation bigint,
    add column keyed_loss_recorded boolean not null default false;

create table engine_session_fact_revisions (
    request_id uuid primary key,
    attempt_id uuid not null references session_attempts (attempt_id) on delete cascade,
    expected_revision bigint not null
);
