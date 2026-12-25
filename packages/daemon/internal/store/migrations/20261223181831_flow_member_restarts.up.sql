-- 20261223181831_flow_member_restarts.up.sql — keep a deferred member's restart owed.
--
-- A member that the flow limit defers keeps its restart obligation in issues.flow_restart_owed,
-- and its root no longer lists it among the members it owes. An earlier daemon reads neither, so
-- dropping the column loses each outstanding restart. Before rollback, drain the obligations on
-- the current release, as docs/rollbacks/20261223181831_flow_member_restarts.md says: resume the
-- project if it is paused, since a paused project's pass clears no obligation and the pause
-- outlives a restart; then remove each flow_target_hours entry and restart the daemon; after its
-- catch-up, its pass clears each obligation and restarts the member, except while admission holds
-- the member's tree (the boot's catch-up of its root, or a Dispatch change to it not yet applied).
-- The guard below refuses while any obligation remains, even with the daemons stopped. A repeated
-- way back is safe.
--
-- begin;
-- do $wayback$ begin if exists (select 1 from information_schema.columns where table_schema=current_schema() and table_name='issues' and column_name='flow_restart_owed') then if exists (select 1 from issues where flow_restart_owed) then raise exception 'drain the flow restart obligations on the current release before rollback: resume the project if it is paused, remove each flow_target_hours entry and restart the daemon, as docs/rollbacks/20261223181831_flow_member_restarts.md says'; end if; end if; end $wayback$;
-- alter table issues drop column if exists flow_restart_owed;
-- delete from schema_version where version = 20261223181831;
-- commit;

alter table issues add column flow_restart_owed boolean not null default false;
