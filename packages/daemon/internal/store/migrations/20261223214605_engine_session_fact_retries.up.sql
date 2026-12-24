-- Way back, with every daemon sharing the database stopped: keep the
-- first-send revisions and loss acknowledgments. Detach the revisions so an
-- earlier rollback can drop the attempt table without erasing the ledger.
-- A later upgrade reuses that ledger even if the earlier attempts are gone.
--
-- begin;
-- alter table if exists engine_session_fact_revisions drop constraint if exists engine_session_fact_revisions_attempt_id_fkey;
-- delete from schema_version where version = 20261223214605;
-- commit;

alter table session_attempts
    add column if not exists keyed_loss_generation bigint,
    add column if not exists keyed_loss_recorded boolean not null default false;

create table if not exists engine_session_fact_revisions (
    request_id uuid primary key,
    attempt_id uuid not null,
    expected_revision bigint not null
);

alter table engine_session_fact_revisions
    add constraint engine_session_fact_revisions_attempt_id_fkey
    foreign key (attempt_id) references session_attempts (attempt_id) on delete cascade not valid;
