-- Stop every daemon. Reconcile pending starts, stops and checked closes with
-- Dispatch and back up the store before dropping the local close evidence.
--
-- begin;
-- alter table outbox drop column if exists run_scoped, drop column if exists run_generation,
--     drop column if exists run_revision, drop column if exists run_claim, drop column if exists retro_start;
-- drop index if exists session_attempts_launch_identity;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
-- where kind in (
--     'supervise', 'issue_suspend', 'issue_bundle', 'issue_release', 'linger_close',
--     'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'issue_branch', 'task_branch', 'task_pull_requests_close', 'task_copy_remove',
--     'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point'
-- );
-- update outbox set payload = payload - 'closedOnChecks'
-- where kind = 'dispatch_status' and payload ? 'closedOnChecks';
-- alter table status_write_ids drop column if exists a1_close_from_epoch;
-- alter table engine_issues drop column if exists a1_close_epoch;
-- delete from schema_version where version = 20261223213027;
-- commit;

alter table status_write_ids add column a1_close_from_epoch bigint;
alter table engine_issues add column a1_close_epoch bigint;

create index session_attempts_launch_identity on session_attempts (claim_token, launch_generation, session_id)
where session_id <> '';

alter table outbox add column run_scoped boolean not null default false,
    add column run_generation bigint,
    add column run_revision bigint,
    add column run_claim text not null default '',
    add column retro_start boolean not null default false;

update outbox o set run_scoped = true
where (kind = 'supervise' and payload->>'op' = 'start')
    or (kind = 'notice' and payload->>'kind' not in ('child-status', 'child-closed'))
    or (kind = 'controller_notice' and payload->>'kind' not in
        ('claim-write-refused', 'session-store-fault', 'worker-stalled', 'stall-stopped', 'core-obligation-alert'))
    or kind in ('engine_request', 'role_message', 'agent_message', 'phase_ended',
                'hook_prompt', 'cap_prompt', 'update_ask', 'merge_queue_read',
                'merge_queue_removal', 'conflict_confirm', 'merge_forward', 'wait_due');

update outbox o set run_generation = case
        when kind = 'supervise' and jsonb_typeof(payload->'generation') = 'number' then nullif((payload->>'generation')::bigint, 0)
        else (select generation from issues where key = o.issue) end,
    run_claim = coalesce(
        case when kind = 'notice' then
            case
                when payload->>'kind' = 'core-obligation-owner' then coalesce(payload->>'claim', '')
                when (payload->>'kind' = 'pr-merged-into-base'
                  or (payload->>'role' = 'architect' and payload->>'kind' in ('worker-died', 'worker-stalled', 'provider-errors', 'claim-write-refused')))
                  and not exists (select 1 from issues where key = o.issue and key = tree) then ''
                else 'legion-' || lower(project) || '-' || lower(issue) || '-architect'
            end
        end,
        case when kind = 'role_message' then payload->>'role' end,
        nullif(payload->>'claim', ''),
        case when kind = 'wait_due' then (select s.claim from step_starts s
            where s.issue = o.issue and s.declared_wait->>'id' = o.payload->>'id' limit 1) end,
        case when kind in ('supervise', 'agent_message', 'phase_ended', 'hook_prompt', 'cap_prompt', 'update_ask', 'notice')
            then 'legion-' || lower(project) || '-' || lower(issue) || '-' || coalesce(payload->>'role', 'architect') end, ''),
    retro_start = kind = 'supervise' and
        (coalesce(payload->>'retroWake' = 'true', false) or coalesce(payload->>'retroRun' not in ('', '0'), false))
where run_scoped;

update outbox o set run_epoch = case
    when kind = 'engine_request' then (select r.run_epoch from engine_requests r where r.request_id::text = o.payload->>'request_id')
    when run_generation is not null then daemon_legacy_run_epoch(issue, run_generation)
    else (select i.run_epoch from issues i where i.key = o.issue)
end where run_scoped;

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
where kind in (
    'supervise', 'engine_run_stop', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'issue_branch', 'task_branch', 'task_pull_requests_close', 'task_copy_remove',
    'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point'
);
