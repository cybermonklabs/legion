-- This migration carries no way back: an earlier daemon ignores these
-- columns and this table. Retain the first-send revisions and the acknowledged
-- loss notices so upgrading again can resume outstanding sends.

alter table session_attempts
    add column keyed_loss_generation bigint,
    add column keyed_loss_recorded boolean not null default false;

create table engine_session_fact_revisions (
    request_id uuid primary key,
    attempt_id uuid not null references session_attempts (attempt_id) on delete cascade,
    expected_revision bigint not null
);
