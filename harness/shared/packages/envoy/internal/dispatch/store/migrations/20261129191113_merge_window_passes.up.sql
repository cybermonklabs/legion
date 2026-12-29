-- Completed and pending inputs are shared by every evaluator replica. The repository's
-- session gate orders invalidation, posting and completion; no transaction spans HTTP work.
-- Neither these rows nor attempt reservations notify the evaluator of its own writes.
create table merge_window_passes (
    repo text primary key,
    completed text not null default '',
    pending text not null default '',
    retry_at timestamptz,
    failures integer not null default 0
);

-- Every reservation counts until a locally held request explicitly releases it. A transport
-- error remains an attempt because GitHub may have received the request.
create table merge_window_post_attempts (
    id bigint generated always as identity primary key,
    installation text not null,
    attempted_at timestamptz not null
);
create index merge_window_post_attempts_installation_time
    on merge_window_post_attempts (installation, attempted_at);
