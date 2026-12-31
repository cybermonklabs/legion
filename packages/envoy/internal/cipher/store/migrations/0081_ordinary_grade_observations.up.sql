create table ordinary_grade_observations (
    observation_id text primary key,
    admission_id text not null references ordinary_grade_installs (admission_id),
    scope bytea not null check (octet_length(scope) between 1 and 131072),
    envelope bytea not null check (octet_length(envelope) between 1 and 4194304),
    expires_at timestamptz not null check (isfinite(expires_at)),
    reservation_id text,
    resumed_from text check (resumed_from <> observation_id),
    continuation_envelope bytea check (octet_length(continuation_envelope) between 1 and 4194304)
);

create index ordinary_grade_observations_expiry on ordinary_grade_observations (expires_at);

-- The roster reads each admission's newest ticket through this index, and deleting an admission's
-- rows checks its observations through it.
create index ordinary_grade_observations_admission on ordinary_grade_observations (admission_id, expires_at);

-- Safe maintenance query. Run it separately from migration application, after migrations 0082
-- (pending_grade) and 0083 (ordinary_grade_install_retirements). An admission is current while no
-- later push of its run supersedes it and the writer has not retired it (ordinaryGradeInstallCurrent
-- in store/ordinary_grade_installs.go). A superseded or retired admission is never current again:
-- it gets no ticket, resume, import or forward, so every expired observation of it can go. A current
-- admission keeps an expired observation that holds a frozen closure, which the writer's journal may
-- still resume from, or a pending grade, whose import the writer may still acknowledge after the
-- ticket expires. An expired reservation cannot advance or be assigned again.
-- delete from ordinary_grade_observations o using ordinary_grade_installs a
-- where o.admission_id = a.admission_id and o.expires_at <= statement_timestamp()
--   and ((o.continuation_envelope is null and o.pending_grade is null) or exists (
--       select from ordinary_grade_installs other where other.run_uuid = a.run_uuid
--         and other.event_id <> a.event_id and other.pushed_at >= a.pushed_at
--   ) or exists (
--       select from ordinary_grade_install_retirements retired where retired.admission_id = a.admission_id
--   ));

-- To also prune a current admission's closures and pending grades, pause journal writers and use
-- the authoritative journal to identify expired observations that its resume records no longer
-- reference and whose pending grade it no longer acknowledges. Pass that admission and those
-- observation IDs to this delete before resuming the writers.
-- delete from ordinary_grade_observations
-- where admission_id = $1 and observation_id = any($2::text[]) and expires_at <= statement_timestamp();
