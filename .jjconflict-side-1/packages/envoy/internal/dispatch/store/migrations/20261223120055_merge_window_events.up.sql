-- Add event positions, repair and gap records, and file counts for the merge window.
-- The previous release ignores the new tables and columns. After an upgrade,
-- the first repair reads the full repository. Rolling back needs only the earlier image.

create table merge_window_event_positions (
    repo text primary key,
    stream_seq bigint not null,
    applied_at timestamptz not null
);

create table merge_window_repairs (
    repo text not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    reason text not null,
    owed_at timestamptz not null,
    primary key (repo, number)
);

create table merge_window_event_gaps (
    id bigint generated always as identity primary key,
    repo text,
    reason text not null,
    recorded_at timestamptz not null
);

create table merge_window_event_stream (
    stream text primary key,
    stream_id text not null,
    caught_up_at timestamptz
);

create table merge_window_base_moves_owed (
    repo text not null,
    base_ref text not null,
    owed_at timestamptz not null,
    primary key (repo, base_ref)
);

alter table merge_window_repositories
    add column complete_read_at timestamptz,
    add column repair_passes bigint not null default 0,
    add column base_moved_at timestamptz,
    add column mergeable_unknown_reads bigint not null default 0,
    add column mergeable_unknown_base text,
    add column code_owners_owed boolean not null default true;

alter table pull_request_window_facts
    add column changed_files bigint,
    add column additions bigint,
    add column deletions bigint;

alter table pull_request_window_files
    add column changed_files bigint,
    add column additions bigint,
    add column deletions bigint;
