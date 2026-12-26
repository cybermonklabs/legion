-- The first prompt chooses whether a binding is usable. Keeping that choice prevents a late
-- Dispatch reply or a daemon restart from changing an already delivered legacy task.
--
-- Run `legion prepare-downgrade` for every project before stopping its daemon.
-- This way back refuses an unverified binding. Run it with all daemons on the database stopped:
--
-- begin;
-- do $$ begin
--   if exists (select 1 from workflow_report_launches where not downgrade_verified) then
--     raise exception 'report bindings still need verification by legion prepare-downgrade';
--   end if;
-- end $$;
-- delete from outbox where kind = 'report_read';
-- delete from outbox where kind = 'report_return';
-- drop index if exists outbox_pause_due;
-- create index outbox_pause_due on outbox (project, next_at)
--   where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
--                  'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message',
--                  'check_wake', 'check_look', 'check_bound', 'wait_due')
--      or (kind = 'supervise' and payload->>'op' = 'start');
-- update outbox set payload = payload - 'reportable'
--   where kind = 'step_record' and payload ? 'reportable';
-- update step_starts set record = record - 'reportable' where record ? 'reportable';
-- drop table if exists workflow_report_launches;
-- drop table if exists workflow_report_downgrades;
-- delete from schema_version where version = 20261224210017;
-- commit;

create table workflow_report_launches (
    issue text not null references issues(key) on delete cascade,
    run uuid not null,
    launch bigint not null check (launch > 0),
    claim text not null,
    role text not null,
    session text not null,
    binding_id uuid not null,
    prepared boolean not null default false,
    given boolean,
    task_context jsonb,
    retired boolean not null default false,
    bind_started boolean not null default false,
    downgrade_verified boolean not null default false check (not downgrade_verified or retired),
    primary key (run, launch)
);

create table workflow_report_downgrades (
    project text primary key
);

create trigger workflow_report_launches_tree_fence after insert or update or delete on workflow_report_launches
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger workflow_report_launches_truncate_fence before truncate on workflow_report_launches
    for each statement execute function legion_tree_fence();

create trigger workflow_report_downgrades_tree_fence after insert or update or delete on workflow_report_downgrades
    for each row execute function legion_tree_fence('exclusive');
create trigger workflow_report_downgrades_truncate_fence before truncate on workflow_report_downgrades
    for each statement execute function legion_tree_fence();

create index workflow_report_launches_current
    on workflow_report_launches (claim, launch desc)
    where given;

drop index if exists outbox_pause_due;
create index outbox_pause_due on outbox (project, next_at)
  where kind in ('notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'role_message',
                 'update_ask', 'merge_forward', 'merge_queue_removal', 'agent_message', 'report_return',
                 'check_wake', 'check_look', 'check_bound', 'wait_due')
     or (kind = 'supervise' and payload->>'op' = 'start');
