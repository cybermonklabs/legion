-- A prior daemon does not consult this cache. This migration carries no way back.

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
    primary key (dependent, blocker)
);
