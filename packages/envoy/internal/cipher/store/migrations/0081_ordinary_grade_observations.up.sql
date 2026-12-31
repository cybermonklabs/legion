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

-- Safe maintenance query. A current admission's frozen closure may still be named by the writer's
-- journal after forwarding expires. An expired reservation cannot advance or be assigned again.
-- Run the delete below separately from migration application.
-- delete from ordinary_grade_observations o using ordinary_grade_installs a
-- where o.admission_id = a.admission_id and o.expires_at <= statement_timestamp()
--   and (o.continuation_envelope is null or exists (
--       select from ordinary_grade_installs other where other.run_uuid = a.run_uuid
--         and other.event_id <> a.event_id and other.pushed_at >= a.pushed_at
--   ));

-- To also prune closures for a current admission, pause journal writers and use the authoritative
-- journal to identify expired observations that its resume records no longer reference.
-- Pass that admission and those retired IDs to this delete before resuming the writers.
-- delete from ordinary_grade_observations
-- where admission_id = $1 and observation_id = any($2::text[]) and expires_at <= statement_timestamp();
