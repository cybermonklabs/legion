-- blocker_merge_reads caches evidence.
-- blocker_merge_acceptances stores provisional and merge acceptances, and when the daemon first
-- saw a blocker reopen with incomplete evidence.
--
-- Run the way back below only when every daemon sharing the database rolls back past this release,
-- before the way back of 20261222035058_tree_fence, whose function these tables' triggers call.
-- A daemon that stays on this release still needs both tables.
-- Clean each rolling-back project's state outbox as docs/rollbacks/20261222161319_blocker_merge_reads.md says.
--
-- Dropping these tables removes their fence triggers and loses cached evidence and both kinds of
-- acceptance, but leaves the issue, plan and step records intact.
-- The earlier daemon judges a started dependent's wait by the blocker's done status alone.
-- It can hold that dependent again rather than let it proceed on a merge the earlier daemon does not judge.
-- The roll forward recreates empty tables.
-- Fresh reads fill the cache and admission records the acceptances that the evidence still supports.
--
-- begin;
-- drop table if exists blocker_merge_acceptances;
-- drop table if exists blocker_merge_reads;
-- delete from schema_version where version = 20261222161319;
-- commit;

create table blocker_merge_reads (
    project text not null,
    issue text not null,
    dispatch_seq bigint not null,
    read_at timestamptz not null,
    evidence jsonb not null,
    primary key (project, issue)
);

create trigger blocker_merge_reads_tree_fence after insert or update or delete on blocker_merge_reads
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger blocker_merge_reads_truncate_fence before truncate on blocker_merge_reads
    for each statement execute function legion_tree_fence();

create table blocker_merge_acceptances (
    dependent text not null,
    blocker text not null,
    generation bigint not null,
    kind text not null check (kind in ('merge', 'done')),
    reopen_seen_at timestamptz check (kind = 'done' or reopen_seen_at is null),
    primary key (dependent, blocker)
);

create trigger blocker_merge_acceptances_tree_fence after insert or update or delete on blocker_merge_acceptances
    for each row execute function legion_tree_fence('issue', 'dependent');
create trigger blocker_merge_acceptances_truncate_fence before truncate on blocker_merge_acceptances
    for each statement execute function legion_tree_fence();
