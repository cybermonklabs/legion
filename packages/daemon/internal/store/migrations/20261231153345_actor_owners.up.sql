-- 20261231153345_actor_owners.up.sql — the daemon's record of each Agent Substrate actor that it owns.
--
-- The daemon writes a row before each call to Agent Substrate that changes the actor. A row is keyed by
-- its atespace and name, because it exists before CreateActor gives the actor its UID; actor_uid is
-- written once, and is never ''. A row is live until deleted_at is set: until the actor is recorded
-- gone, or recorded as never made. An owner (project, owner_kind, owner_key) has at most one live row.
-- The constraint actor_owners_live holds that rule: it is unique over the owner and live, a stored
-- column that is true while deleted_at is null and null after it is set, and two nulls never collide.
-- So an owner can reserve a new actor only after its old actor is recorded gone, not while the old
-- actor is only intended deleted. project is in capitals, as issues.project holds it, so that one project
-- has one spelling here and one live controller. A controller's owner_key is its project. A row is intended deleted
-- exactly when it holds a delete reason: cleanup or rescued for an actor that the daemon deletes, and
-- unbound for a row whose actor CreateActor never made. Only a row intended deleted has deleted_at. A
-- row with the reason cleanup or rescued holds its actor_uid, because the daemon records either reason
-- by the UID. A row with the reason unbound is closed and holds no actor_uid.
-- earliest_timer_at is one deadline for each actor: the earliest timer deadline over the actor's sessions.
-- The owner resumes the actor 60 to 75 seconds before it, as the INFRA-9380 spec (v131, line 241) says:
-- "the owner resumes the actor 60 to 75 seconds before the earliest deadline that PID 1 handed it". A
-- deadline of a session that has since ended causes only an early, harmless wake. A row of owner_kind
-- 'issue' names its issue by owner_key alone. A reader that needs the issue's tree joins issues, because
-- an issue can move to another tree. So does a reader that needs its repository, because a repository
-- can be renamed.
--
-- The table carries the write fence of the exclusive class (record/fence_test.go): a transaction that
-- holds tree keys cannot write it, and runs again under the exclusive barrier. Outside a fact, the store
-- writes it in transactions of its own, which hold no tree keys. The class keeps the table's reads out
-- of the read fence.
--
-- The way back. An older daemon does not read this table, so it cannot find or delete the actors that
-- the table names. So each actor that a live row names must be gone before the table is dropped. Stop
-- the rollback if, for any live row, you are not sure which actor the row owns, that the actor's work
-- is saved, or that the actor is gone.
-- 1. Stop every daemon that shares the database. Note the time when the last one stopped.
-- 2. Wait at least 10 minutes after the last daemon stopped, and note the time when the wait ended. A
--    CreateActor that a daemon sent before it stopped can still make its actor after the daemon
--    stopped, until Agent Substrate ends the call, and Agent Substrate ends each call after 10 minutes
--    (maxRPCDeadline, sjawhar/substrate 7da0180f cmd/ateapi/internal/server/server.go:56).
-- 3. Confirm that each such create has settled. The end of the call does not stop the create at
--    once: CreateActor writes the actor with one insert into actors (atepg/actor.go:48 at the same
--    commit), and the driver sends the database's cancel of that insert asynchronously, so an insert
--    that waits on a lock can still commit after the wait. The read reaches back to the end of the
--    wait, not only to the stop, because the insert can begin after the daemon stopped, while the
--    call lasts (for example after a wait for a connection of the pool), but not after the call ended.
--    So confirm on Agent Substrate's database that no transaction that began before the end of the
--    wait of step 2 is still open. As a role that can read every session of pg_stat_activity
--    (pg_read_all_stats), with <end> the time when the wait of step 2 ended, this read must return no
--    row:
--      select pid, state, xact_start, left(query, 120) from pg_stat_activity where datname = current_database() and xact_start <= '<end>';
--    If it returns a row, wait for that transaction to end and read again. If you cannot run the
--    read, keep each row with no actor_uid open and stop the rollback. Read Agent Substrate's actors
--    only after this confirmation.
-- 4. List the live rows:
--      select project, owner_kind, owner_key, atespace, actor_name, actor_uid, template, created_at from actor_owners where deleted_at is null;
-- 5. For each live row, save the actor's work first: push it, or copy it to a rescue copy. Then check
--    the files themselves, not only a record that says the work is saved: the pushed commit on the
--    remote, or the files in the rescue copy. Do not delete the actor before this check passes.
-- 6. Get the actor's UID. A row with an actor_uid holds it. For a row with no actor_uid, CreateActor
--    can have made the actor before the daemon recorded its UID: call GetActor with the row's atespace
--    and actor_name, and check that the actor it returns is the one that this row reserved: it has the
--    row's template, and it was made after the row's created_at. Delete the actor through Agent
--    Substrate with that UID as the guard. Never delete an actor by its name alone.
-- 7. Confirm that the actor is gone, and then close its row. For an actor that you deleted:
--      update actor_owners set actor_uid = '<uid>', intended_state = 'deleted', delete_reason = case delete_reason when '' then 'rescued' else delete_reason end, deleted_at = clock_timestamp() where atespace = '<atespace>' and actor_name = '<actor_name>' and coalesce(actor_uid, '<uid>') = '<uid>' and deleted_at is null;
--    For a row with no actor_uid where GetActor, read after the confirmation of step 3, finds no
--    actor, CreateActor never made the actor:
--      update actor_owners set intended_state = 'deleted', delete_reason = 'unbound', deleted_at = clock_timestamp() where atespace = '<atespace>' and actor_name = '<actor_name>' and actor_uid is null and deleted_at is null;
--    If the outcome of a create of the row's actor is still unknown, keep the row open and stop the
--    rollback. Each update must change one row.
-- 8. Run the way back. It refuses while a live row stands. It also drops each row's transition, timer
--    and suspended time.
--
-- begin;
-- lock table actor_owners in access exclusive mode;
-- do $way_back$
-- begin
--     if exists (select 1 from actor_owners where deleted_at is null) then
--         raise exception 'actor_owners holds a live row: delete its actor and close the row first';
--     end if;
-- end $way_back$;
-- drop table actor_owners;
-- delete from schema_version where version = 20261231153345;
-- commit;
create table actor_owners (
    atespace              text        not null,
    actor_name            text        not null,
    actor_uid             text        unique,
    project               text        not null check (project ~ '^[A-Z][A-Z0-9]*$'),
    owner_kind            text        not null check (owner_kind in ('issue', 'controller')),
    owner_key             text        not null,
    template              text        not null,
    intended_state        text        not null check (intended_state in ('running', 'suspended', 'deleted')),
    transition_id         text        not null default '',
    transition_phase      text        not null default '',
    transition_started_at timestamptz,
    earliest_timer_at     timestamptz,
    suspended_since       timestamptz,
    suspended_seconds     bigint      not null default 0,
    delete_reason         text        not null default '' check (delete_reason in ('', 'cleanup', 'rescued', 'unbound')),
    deleted_at            timestamptz,
    live                  boolean     generated always as (case when deleted_at is null then true end) stored,
    revision              bigint      not null default 1,
    created_at            timestamptz not null default clock_timestamp(),
    updated_at            timestamptz not null default clock_timestamp(),
    primary key (atespace, actor_name),
    constraint actor_owners_live unique (project, owner_kind, owner_key, live),
    constraint actor_owners_controller_key check (owner_kind <> 'controller' or owner_key = project),
    constraint actor_owners_reason_when_deleted check ((intended_state = 'deleted') = (delete_reason <> '')),
    constraint actor_owners_closed_when_deleted check (deleted_at is null or intended_state = 'deleted'),
    constraint actor_owners_uid_not_empty check (actor_uid <> ''),
    constraint actor_owners_unbound check (delete_reason <> 'unbound' or (actor_uid is null and deleted_at is not null)),
    constraint actor_owners_bound check (delete_reason not in ('cleanup', 'rescued') or actor_uid is not null)
);
create trigger actor_owners_tree_fence after insert or update or delete on actor_owners
    for each row execute function legion_tree_fence('exclusive');
create trigger actor_owners_truncate_fence before truncate on actor_owners
    for each statement execute function legion_tree_fence();
