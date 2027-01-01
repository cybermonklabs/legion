-- Each grading producer a broker observation verified for an admission: the run, the merge job,
-- its attempt, the graded commit and the job's completion time. The roster's pending grade is the
-- newest of them, and there is none when that newest one already has an import receipt.
create table ordinary_grade_producers (
    admission_id text not null references ordinary_grade_installs (admission_id),
    run_id bigint not null check (run_id > 0),
    job_id bigint not null check (job_id > 0 and job_id < 4611686018427387904),
    producer_attempt bigint not null check (producer_attempt > 0),
    push text not null check (push ~ '^[0-9a-f]{40}$'),
    completed_at timestamptz not null check (isfinite(completed_at)),
    primary key (admission_id, run_id, job_id, producer_attempt, push)
);

create index ordinary_grade_producers_newest
    on ordinary_grade_producers (admission_id, completed_at desc, run_id desc, job_id desc);

-- The writer retires an admission once its run has ended. A retired admission is never current
-- again: it gets no ticket, resume, import or forward. A newer admission of the same run is current.
create table ordinary_grade_install_retirements (
    admission_id text primary key references ordinary_grade_installs (admission_id),
    retired_at timestamptz not null default now()
);
