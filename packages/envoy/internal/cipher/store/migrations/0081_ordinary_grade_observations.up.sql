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
