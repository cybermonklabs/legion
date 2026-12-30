-- replaces: 20261222141718_ci_check_runs.up.sql sha256:0ae0af498808818dd70deeafec24bd20c9639bf6dbf277d3c9b8d8cba223b477
create table ci_check_runs (
    check_run_id bigint primary key,
    repository_id bigint not null,
    repo text not null,
    head_sha text not null,
    name text not null,
    app_id bigint not null,
    app_slug text not null,
    check_suite_id bigint not null,
    status text not null,
    conclusion text not null default '',
    started_at timestamptz,
    completed_at timestamptz,
    html_url text not null,
    output_title text not null default '',
    output_summary text not null default '',
    unresolved boolean not null default false,
    unresolved_at timestamptz,
    body_omitted boolean not null default false,
    gone boolean not null default false,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    read_boundary bigint,
    read_boundary_epoch bigint,
    read_boundary_at timestamptz,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null
);

create index ci_check_runs_head on ci_check_runs (lower(repo), head_sha);

-- The reader's second arm: a head's rows under the repository id another spelling of the repository
-- names, so a renamed repository's rows stay one head (cievents.Read).
create index ci_check_runs_repository_head on ci_check_runs (repository_id, head_sha);

create index ci_check_runs_suite_name on ci_check_runs (check_suite_id, name);

create index ci_check_runs_open on ci_check_runs (lower(repo), head_sha)
    where status <> 'completed' or unresolved or body_omitted;

create table ci_event_positions (
    durable text not null,
    -- worker numbers the intake's workers, 0 to 3, which smallint holds.
    -- squawk-ignore prefer-bigint-over-smallint
    worker smallint not null default 0,
    last_applied_seq bigint not null,
    last_applied_published_at timestamptz not null,
    last_commit_at timestamptz not null,
    oldest_open_published_at timestamptz,
    fetched_published_at timestamptz,
    fetched_seq bigint,
    stream_epoch bigint,
    consumer_created bigint,
    behind_since timestamptz,
    primary key (durable, worker)
);

create table ci_event_projections (
    kind text primary key,
    -- version numbers a handler's projection, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    applied_at timestamptz not null default now()
);

create table ci_event_parked (
    stream_epoch bigint not null,
    stream_seq bigint not null,
    kind text not null,
    subject text not null,
    delivery text not null,
    reason text not null check (reason in ('undecodable', 'no_handler', 'poison')),
    error text not null default '',
    payload text not null,
    published_at timestamptz not null,
    parked_at timestamptz not null default now(),
    not_before timestamptz not null default now(),
    -- attempts counts a parked row's replays, at most 25, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    attempts integer not null default 0,
    primary key (stream_epoch, stream_seq)
);

-- The intake's check after each fetch (cievents.Replayer.Due) reads two indexes alone, a probe of each
-- per handled kind: this one gives the kind's earliest not_before (min, one entry), whether a row of
-- it is due; ci_event_parked_retried gives the most attempts of its retried rows (max, one entry),
-- its retry gauge. Neither reads a row per parked message, whatever the backlog.
create index ci_event_parked_due on ci_event_parked (kind, not_before, stream_epoch, stream_seq)
    where reason = 'no_handler';
create index ci_event_parked_retried on ci_event_parked (kind, attempts)
    where reason = 'no_handler' and attempts > 0;
-- The intake's duplicate check for a kind this build parks (cievents.alreadyApplied): a copy of a
-- parked delivery under a newer stream sequence finds its row here and is not parked twice.
create index ci_event_parked_delivery on ci_event_parked (delivery);

create table ci_event_gaps (
    id bigint generated always as identity primary key,
    stream_epoch bigint not null,
    first_seq bigint not null,
    last_seq bigint not null,
    gap_from timestamptz not null,
    gap_to timestamptz not null,
    detected_at timestamptz not null default now(),
    closed_at timestamptz,
    -- When the intake counted the row in envoy_dispatch_ci_intake_gap_messages_total, whoever wrote it.
    counted_at timestamptz
);
create index ci_event_gaps_open on ci_event_gaps (stream_epoch, closed_at);
create index ci_event_gaps_uncounted on ci_event_gaps (id) where counted_at is null;

-- A held claim pending its holder's acknowledgement (cievents.applyHandlers): written with the claim
-- in the batch's transaction when a handler holds a message, deleted when the work acknowledges it or
-- hands it back. A copy the server delivers again while the row stands is live work, not a
-- duplicate, so held work a stop or a crash cut off runs again.
create table ci_event_held (
    delivery_id text not null,
    effect text not null,
    held_at timestamptz not null default now(),
    primary key (delivery_id, effect)
);
