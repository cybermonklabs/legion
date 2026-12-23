-- Stop every daemon. Reconcile pending starts, stops and checked closes with
-- Dispatch and back up the store before dropping the local close evidence.
--
-- begin;
-- create or replace function daemon_outbox_run_epoch(p_issue text, p_kind text, p_payload jsonb) returns bigint
-- language sql stable as $$
--     select case
--         when p_kind in ('engine_run_stop', 'state_change', 'state_admission', 'state_boot') then null
--         when p_kind = 'engine_request' then (select r.run_epoch from engine_requests r where r.request_id::text = p_payload->>'request_id')
--         when jsonb_typeof(p_payload->'generation') = 'number'
--             then daemon_legacy_run_epoch(p_issue, (p_payload->>'generation')::bigint)
--         else (select run_epoch from issues where key = p_issue)
--     end
-- $$;
-- drop function if exists daemon_outbox_epoch_current(text, jsonb, bigint, bigint, text, text, bigint);
-- drop function if exists daemon_outbox_post_close_start(text, jsonb);
-- drop function if exists daemon_outbox_epoch_scoped(text, jsonb);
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

create function daemon_outbox_epoch_scoped(p_kind text, p_payload jsonb) returns boolean
language sql immutable as $$
    select case p_kind
      when 'supervise' then coalesce(p_payload->>'op' = 'start', false)
      when 'notice' then coalesce(p_payload->>'kind' not in ('child-status', 'child-closed'), false)
      when 'controller_notice' then coalesce(p_payload->>'kind' not in
        ('claim-write-refused', 'session-store-fault', 'worker-stalled', 'stall-stopped'), false)
      else p_kind in ('engine_request', 'role_message', 'agent_message', 'phase_ended',
                      'hook_prompt', 'cap_prompt', 'update_ask', 'merge_queue_read',
                      'merge_queue_removal', 'conflict_confirm', 'merge_forward', 'wait_due')
    end
$$;

create function daemon_outbox_post_close_start(p_kind text, p_payload jsonb) returns boolean
language sql immutable as $$
    select p_kind = 'supervise' and p_payload->>'op' = 'start'
       and (coalesce(p_payload->>'retroWake' = 'true', false) or
            coalesce(p_payload->>'retroRun' not in ('', '0'), false))
$$;

create function daemon_outbox_epoch_current(p_kind text, p_payload jsonb, p_run bigint,
                                           p_current bigint, p_mode text, p_status text, p_close bigint)
returns boolean language sql immutable as $$
    select case
      when not daemon_outbox_epoch_scoped(p_kind, p_payload) then true
      when p_current is null then p_run is null and p_kind <> 'engine_request'
      when p_run is null then p_current = 1 and p_mode = 'a1' and p_kind <> 'engine_request'
      when p_run = p_current then true
      else coalesce(p_mode = 'a1' and p_status = 'done' and p_close = p_current
                    and p_run = p_current - 1 and daemon_outbox_post_close_start(p_kind, p_payload), false)
    end
$$;
create or replace function daemon_outbox_run_epoch(p_issue text, p_kind text, p_payload jsonb) returns bigint
language sql stable as $$
    select case
        when not daemon_outbox_epoch_scoped(p_kind, p_payload) then null
        when p_kind = 'engine_request' then (select r.run_epoch from engine_requests r where r.request_id::text = p_payload->>'request_id')
        when jsonb_typeof(p_payload->'generation') = 'number' and (p_payload->>'generation')::bigint > 0
            then daemon_legacy_run_epoch(p_issue, (p_payload->>'generation')::bigint)
        else (select i.run_epoch from issues i where i.key = p_issue)
    end
$$;

update outbox set run_epoch = null
where run_epoch is not null and not daemon_outbox_epoch_scoped(kind, payload);

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
where kind in (
    'supervise', 'engine_run_stop', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'issue_branch', 'task_branch', 'task_pull_requests_close', 'task_copy_remove',
    'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point'
);
