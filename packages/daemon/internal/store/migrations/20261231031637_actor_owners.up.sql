-- 20261231031637_actor_owners.up.sql — the daemon's record of each Agent Substrate actor that it owns.
--
-- The daemon writes a row before each call to Agent Substrate that changes the actor. A row is keyed by
-- its atespace and name, because it exists before CreateActor gives the actor its UID; actor_uid is
-- written once. At most one row of an owner (project, owner_kind, owner_key) is not intended deleted.
-- tree holds the root of the issue's tree, and '' for the controller.
--
-- The table carries the write fence of the exclusive class (record/fence_test.go): a transaction that
-- holds tree keys cannot write it, and runs again under the exclusive barrier. Outside a fact, the store
-- writes it in transactions of its own, which hold no tree keys. The class keeps the table's reads out
-- of the read fence, and the fence never reads the tree column, whose value a hand-over of the issue to
-- another tree can leave out of date.
--
-- Run the way back with every daemon sharing the database stopped. An older daemon does not read this
-- table, so it can neither find nor delete the actors that the table names. Before the way back, list them:
--   select project, owner_kind, owner_key, atespace, actor_name, actor_uid from actor_owners where deleted_at is null;
--
-- begin;
-- drop table actor_owners;
-- delete from schema_version where version = 20261231031637;
-- commit;
create table actor_owners (
    atespace              text        not null,
    actor_name            text        not null,
    actor_uid             text        unique,
    project               text        not null,
    owner_kind            text        not null check (owner_kind in ('issue', 'controller')),
    owner_key             text        not null,
    tree                  text        not null default '',
    template              text        not null,
    repository            text        not null default '',
    intended_state        text        not null check (intended_state in ('running', 'suspended', 'deleted')),
    transition_id         text        not null default '',
    transition_phase      text        not null default '',
    transition_started_at timestamptz,
    earliest_timer_at     timestamptz,
    suspended_since       timestamptz,
    suspended_seconds     bigint      not null default 0,
    delete_reason         text        not null default '' check (delete_reason in ('', 'cleanup', 'rescued')),
    deleted_at            timestamptz,
    revision              bigint      not null default 1,
    created_at            timestamptz not null default now(),
    updated_at            timestamptz not null default now(),
    primary key (atespace, actor_name)
);
create unique index actor_owners_live on actor_owners (project, owner_kind, owner_key)
    where intended_state <> 'deleted';
create trigger actor_owners_tree_fence after insert or update or delete on actor_owners
    for each row execute function legion_tree_fence('exclusive');
create trigger actor_owners_truncate_fence before truncate on actor_owners
    for each statement execute function legion_tree_fence();
