-- blocker_merge_reads caches evidence: what a blocker's Dispatch and GitHub reads answered, by
-- project and blocker. Like dispatch_issues it holds readings, not one tree's state, so the write
-- fence leaves it open: a fence keyed by the blocker would make every tick's evidence write of a
-- blocker in another tree or project run again as exclusive.
-- blocker_merge_acceptances stores provisional and merge acceptances, and when the daemon first
-- saw a blocker reopen with incomplete evidence; each row is its dependent's state, fenced by it.
--
-- A database that ran an earlier build of this release already holds the tables, so the migration
-- creates each table only where it is absent and replaces its triggers.
--
-- Run the way back below only when every daemon sharing the database rolls back past this release,
-- before the way back of 20261222035058_tree_fence, whose function the acceptances' triggers call.
-- A daemon that stays on this release still needs both tables.
-- Clean each rolling-back project's state outbox: the daemon queues a state_change with the
-- generation field on an issue's first write and whenever its generation changes, even where
-- blocker_merge_ends_wait is off, and the earlier daemon rejects that field and retries the row
-- without delivering it, which holds up every later state event for the project, the earlier
-- daemon's boot event included. Run packages/daemon/internal/store/generation_way_back.sql once
-- for each project rolling back, after the daemons stop and before the earlier image is pinned —
-- the runbook's steps 2 and 7, docs/kubernetes/the-ways-back-a-rollback-runs.md, which lists that
-- procedure under the SQL that belongs to no migration.
--
-- The daemon queues a state_change with the generation field on an issue's first write and whenever
-- its generation changes, even if blocker_merge_ends_wait is off. The earlier daemon rejects that
-- field and retries the row without delivering it. That row holds up every later state event for
-- the project, including the earlier daemon's boot event. The rollback procedure is
-- docs/kubernetes/the-ways-back-a-rollback-runs.md, and the procedure that cleans the state outbox
-- is packages/daemon/internal/store/generation_way_back.sql. After stopping the daemons in the
-- rollback procedure, run it once for each project rolling back, before starting the earlier image:
-- with every daemon stopped, at any point after the runbook's step 2 and before its step 7. Replace
-- <PROJECT> with that project's project key from legion.yaml. The procedure removes generation from
-- the project's queued changes and preserves the remaining fields in order. It deletes a row only
-- if generation was its only change, because the earlier daemon rejects empty changes too. When a
-- message starts past the expected sequence, Dispatch reads the daemon's whole state again (GET
-- /legion/v1/state?view=observed). If a message carries rows on both sides of a deleted row, it
-- skips a sequence inside the message. Dispatch refuses that message and logs `legion intake:
-- decode a state message; acknowledging it` at ERROR. The next message starts past the expected
-- sequence and triggers the whole read.
--
-- From the repository root, print the procedure with your project key in place of LEGION, then run
-- it:
--   sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/generation_way_back.sql
--   sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/generation_way_back.sql |
--     PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
--
-- Before you pin the earlier image, remove blocker_merge_ends_wait from legion.yaml where the file
-- sets it. The earlier daemon refuses the file at load (unknown key blocker_merge_ends_wait). Make
-- that edit with every daemon stopped, in the runbook's step 6, before its step 7 pins the earlier
-- image. Nothing of this migration waits for the earlier daemons to start.
--
-- Dropping these tables removes the acceptances' fence triggers and loses cached evidence and both
-- kinds of acceptance, but leaves the issue, plan and step records intact.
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

create table if not exists blocker_merge_reads (
    project text not null,
    issue text not null,
    dispatch_seq bigint not null,
    read_at timestamptz not null,
    evidence jsonb not null,
    primary key (project, issue)
);

drop trigger if exists blocker_merge_reads_tree_fence on blocker_merge_reads;
drop trigger if exists blocker_merge_reads_truncate_fence on blocker_merge_reads;

create table if not exists blocker_merge_acceptances (
    dependent text not null,
    blocker text not null,
    generation bigint not null,
    kind text not null check (kind in ('merge', 'done')),
    reopen_seen_at timestamptz check (kind = 'done' or reopen_seen_at is null),
    primary key (dependent, blocker)
);

drop trigger if exists blocker_merge_acceptances_tree_fence on blocker_merge_acceptances;
create trigger blocker_merge_acceptances_tree_fence after insert or update or delete on blocker_merge_acceptances
    for each row execute function legion_tree_fence('issue', 'dependent');
drop trigger if exists blocker_merge_acceptances_truncate_fence on blocker_merge_acceptances;
create trigger blocker_merge_acceptances_truncate_fence before truncate on blocker_merge_acceptances
    for each statement execute function legion_tree_fence();
