-- 20270101210836_actor_owner_recovery.up.sql — what the daemon records for the recovery and the moves
-- of each Agent Substrate actor that it owns, in its owner record (the INFRA-9380 spec's Recovery,
-- and Upgrades and releases).
--
-- saved is true only while the actor's latest suspend returned success with the actor in SUSPENDED
-- and no resume followed: only then does the daemon resume the actor's snapshot warm. Otherwise it
-- starts the actor cold with its volume. actor_version is the actor's metadata version from the
-- latest answer to a lifecycle call, which UpdateActor takes as its precondition. worker is the
-- worker that the daemon let the actor's latest activation run on: its activation, template, worker
-- pod, node, node UID and Compute Engine instance. After a crash the daemon confirms that this exact
-- worker stopped before it reverts the actor. restarts lists the actor's restarts and its agents'
-- restarts, each with its cause, newest last, at most 200.
--
-- The way back. An older daemon does not read these columns. It resumes every suspended actor with a
-- plain resume, so it would resume the stale memory of an actor whose latest save the daemon did not
-- confirm, and it does not know the owner's own phases (drain-suspending, recover-confirming,
-- cold-reverting, cold-updating, cold-resuming, move-updating). Stop the daemons first. List each
-- live row that such a daemon would resume wrongly, or whose phase it would not go on with:
--
-- select project, owner_kind, owner_key, atespace, actor_name, actor_uid, intended_state, transition_phase, saved
-- from actor_owners
-- where deleted_at is null and (transition_phase in ('drain-suspending', 'recover-confirming', 'cold-reverting',
--   'cold-updating', 'cold-resuming', 'move-updating')
--   or intended_state = 'suspended' and not saved and worker ->> 'activation' is not null)
-- order by project, owner_kind, owner_key;
--
-- For each listed row, start the current daemon again and let it bring the actor up, or delete the
-- actor after its work is pushed or rescued, as the way back of 20270101090740_actor_owners says.
-- Then run the way back. It refuses while such a row stands, and the restart records it drops are
-- only a record: no daemon reads them to decide.
--
-- begin;
-- lock table actor_owners in access exclusive mode;
-- do $way_back$
-- begin
--     if exists (select 1 from actor_owners where deleted_at is null and (transition_phase in ('drain-suspending',
--         'recover-confirming', 'cold-reverting', 'cold-updating', 'cold-resuming', 'move-updating')
--         or intended_state = 'suspended' and not saved and worker ->> 'activation' is not null)) then
--         raise exception 'actor_owners holds a live row that an older daemon would resume wrongly: bring its actor up with the current daemon first';
--     end if;
-- end $way_back$;
-- alter table actor_owners drop column saved, drop column actor_version, drop column worker, drop column restarts;
-- delete from schema_version where version = 20270101210836;
-- commit;
alter table actor_owners
    add column saved boolean not null default false,
    add column actor_version bigint not null default 0 check (actor_version >= 0),
    add column worker jsonb not null default '{}' check (jsonb_typeof(worker) = 'object'),
    add column restarts jsonb not null default '[]' check (jsonb_typeof(restarts) = 'array');
