-- 20270102031020_actor_owner_recovery.up.sql — what the daemon records for the recovery and the moves
-- of each Agent Substrate actor that it owns, in its owner record (the INFRA-9380 spec's Recovery,
-- and Upgrades and releases).
--
-- saved is true only while the actor's latest suspend returned success with the actor in SUSPENDED
-- and no resume started after it: only then does the daemon resume the actor's snapshot warm. A
-- resume clears it in the write that records the resume, before its call. actor_version is the
-- actor's metadata version from the latest answer to a lifecycle call, which UpdateActor takes as its
-- precondition. worker is the worker that the daemon let the actor's latest activation run on: its
-- activation, template, worker pod, node, node UID and Compute Engine instance. After a crash the
-- daemon confirms that this exact worker stopped before it reverts the actor. restarts lists the
-- actor's restarts and its agents' restarts, each with its cause, newest last, at most 200.
-- snapshot_template is the template that the actor's latest completed save was taken on, empty when
-- the actor has none: a resume restores that save only on the same template, so a cold start picks a
-- template other than it. restart_owed is the cause of a cold restart that a move to a released
-- template made owed; the restart is recorded when the next activation starts. update_target is the
-- template of an UpdateActor whose outcome the daemon does not know yet, empty when it knows: the
-- daemon starts no other move until a later answer names the actor's template. template_uids maps
-- each template name to the template UID that a save on it named, so a cold start picks a template
-- on which the latest save restores only volumes.
--
-- Each live record that holds an actor gets its template as snapshot_template: the daemon cannot tell
-- whether such an actor has a save, so it takes the current template as the template of one, and
-- starts the actor cold on another template unless its save is confirmed.
--
-- The way back. An older daemon does not read these columns. It resumes every suspended actor with a
-- plain resume, so it would resume the stale memory of an actor whose latest save the daemon did not
-- confirm, it does not know the owner's own phases (drain-suspending, drain-resuming,
-- recover-confirming, cold-reverting, cold-updating, cold-resuming, move-updating), and it does not
-- settle an update whose outcome is unknown. Stop the daemons first. List each live row that such a
-- daemon would resume wrongly, or whose phase or update it would not go on with:
--
-- select project, owner_kind, owner_key, atespace, actor_name, actor_uid, intended_state, transition_phase, saved
-- from actor_owners
-- where deleted_at is null and (transition_phase in ('drain-suspending', 'drain-resuming', 'recover-confirming',
--   'cold-reverting', 'cold-updating', 'cold-resuming', 'move-updating') or update_target <> ''
--   or intended_state = 'suspended' and not saved and snapshot_template = template)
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
--         'drain-resuming', 'recover-confirming', 'cold-reverting', 'cold-updating', 'cold-resuming', 'move-updating')
--         or update_target <> '' or intended_state = 'suspended' and not saved and snapshot_template = template)) then
--         raise exception 'actor_owners holds a live row that an older daemon would resume wrongly: bring its actor up with the current daemon first';
--     end if;
-- end $way_back$;
-- alter table actor_owners drop column saved, drop column actor_version, drop column worker, drop column restarts,
--     drop column snapshot_template, drop column restart_owed, drop column update_target, drop column template_uids;
-- delete from schema_version where version = 20270102031020;
-- commit;
alter table actor_owners
    add column saved boolean not null default false,
    add column actor_version bigint not null default 0 check (actor_version >= 0),
    add column worker jsonb not null default '{}' check (jsonb_typeof(worker) = 'object'),
    add column restarts jsonb not null default '[]' check (jsonb_typeof(restarts) = 'array'),
    add column snapshot_template text not null default '',
    add column restart_owed text not null default '',
    add column update_target text not null default '',
    add column template_uids jsonb not null default '{}' check (jsonb_typeof(template_uids) = 'object');
update actor_owners set snapshot_template = template where deleted_at is null and actor_uid is not null;
