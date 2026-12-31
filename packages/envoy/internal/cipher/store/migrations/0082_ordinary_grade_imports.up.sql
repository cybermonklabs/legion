alter table ordinary_grade_observations add column pending_grade jsonb;

create table ordinary_grade_imports (
    admission_id text not null references ordinary_grade_installs (admission_id),
    run_id bigint not null check (run_id > 0),
    job_id bigint not null check (job_id > 0),
    producer_attempt bigint not null check (producer_attempt > 0),
    push text not null check (push ~ '^[0-9a-f]{40}$'),
    journal_sequence bigint not null check (journal_sequence > 0),
    journal_generation bigint not null check (journal_generation > 0),
    journal_digest text not null check (journal_digest ~ '^[0-9a-f]{64}$'),
    primary key (admission_id, run_id, job_id, producer_attempt, push)
);
