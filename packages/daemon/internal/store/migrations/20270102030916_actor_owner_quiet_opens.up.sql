-- 20270102030916_actor_owner_quiet_opens.up.sql gives each actor owner record the opens that a quiet
-- suspend owes its agents, and a resume that a wake owes. A quiet suspend closes the turn admission of
-- the actor's agents and releases their roles before it suspends the actor; opens names those agents
-- by their claim tokens, from the close until each agent's launcher confirms an open once the actor
-- runs again, also across a daemon that stops. resume_owed says that a wake came while the record
-- held the actor suspended or in a transition: the owner resumes the actor once the transition ends.
-- The wake writes it in its own transaction, so the wake stands when the daemon stops before it
-- resumes the actor.
--
-- Before running the way back, let the daemon of this build end each transition and send each open,
-- and then stop every daemon using the database: the earlier daemon cannot open an agent that a quiet
-- suspend closed, or resume an actor for a wake that came during a transition.
--
-- begin;
-- lock table actor_owners in access exclusive mode;
-- do $way_back$
-- begin
--     if exists (select 1 from actor_owners where deleted_at is null and (cardinality(opens) > 0 or resume_owed)) then
--         raise exception 'an actor owner record still owes an open or a resume';
--     end if;
-- end $way_back$;
-- alter table actor_owners drop column if exists opens, drop column if exists resume_owed;
-- delete from schema_version where version = 20270102030916;
-- commit;
alter table actor_owners
    add column opens text[] not null default '{}',
    add column resume_owed boolean not null default false;
