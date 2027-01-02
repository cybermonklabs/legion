-- Admission is committed before either the child or the callback can run. An incomplete
-- invocation or callback stays visible after the daemon loses its process or response.
create table answer_invocation_evidence (
    id bigint generated always as identity primary key,
    question_id text not null references answer_questions (id),
    exit_receipt jsonb,
    unique (question_id, id)
);

create table answer_callback_admissions (
    id bigint generated always as identity primary key,
    question_id text not null references answer_questions (id),
    attempt integer not null check (attempt > 0),
    keyed boolean not null,
    acknowledged boolean not null default false,
    unique (question_id, id)
);
