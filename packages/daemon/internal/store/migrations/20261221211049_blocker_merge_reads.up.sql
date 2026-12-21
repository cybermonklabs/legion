-- A prior daemon does not consult these tables.
-- blocker_merge_reads caches evidence.
-- blocker_merge_acceptances stores durable state: acceptances for each dependent and generation.
-- It also stores when the daemon first saw a provisional acceptance's blocker open again with incomplete evidence.
--
-- This migration carries no way back.

create table blocker_merge_reads (
    project text not null,
    issue text not null,
    dispatch_seq bigint not null,
    read_at timestamptz not null,
    evidence jsonb not null,
    primary key (project, issue)
);

create table blocker_merge_acceptances (
    dependent text not null,
    blocker text not null,
    generation bigint not null,
    kind text not null check (kind in ('merge', 'done')),
    reopen_seen_at timestamptz check (kind = 'done' or reopen_seen_at is null),
    primary key (dependent, blocker)
);
