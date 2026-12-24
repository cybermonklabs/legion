-- A queued check can be the only record of an authorized close. Keep its lifecycle work.
-- Run the way back with every daemon stopped. It restores the empty inspection tables and
-- the earlier index predicate. It does not restore retired rows or reopen hold streaks.
-- See docs/rollbacks/20261224005449_no_sandbox_check.md.
--
-- begin;
-- do $check$
-- begin
--   if exists (select 1 from outbox where kind = 'supervise' and payload->>'op' = 'end_session' and payload ? 'podUid') then
--     raise exception 'Finish pod-fenced end_session rows before rollback. The earlier daemon cannot read them.';
--   end if;
-- end $check$;
-- create table if not exists idle_release_declines (
--   project text not null,
--   issue text not null,
--   declined_at timestamptz not null,
--   checked_at timestamptz not null,
--   role text not null check (role <> ''),
--   reason text not null check (reason in ('unpushed_work', 'workspace_unread', 'workspace_no_reader')),
--   head text not null default '',
--   commits integer not null default 0 check (commits >= 0),
--   changed boolean not null default false,
--   started_row bigint not null default 0 check (started_row >= 0),
--   pod_uid text not null default '',
--   told_pod text,
--   told_reason text,
--   claim text not null default '',
--   primary key (project, issue),
--   check (checked_at >= declined_at));
-- create table if not exists issue_pod_disks (
--   issue text not null,
--   pod_uid text not null check (pod_uid <> ''),
--   kept_since timestamptz not null,
--   holds_earlier_work boolean not null,
--   primary key (issue, pod_uid));
-- create table if not exists workspace_no_reader_observations (
--   project text not null,
--   issue text not null,
--   pod_uid text not null check (pod_uid <> ''),
--   operation text not null check (operation in ('idle_release', 'left_pod_close', 'update_round')),
--   evidence text[] not null default '{}',
--   observed_at timestamptz not null,
--   last_read_at timestamptz,
--   last_evidence text[],
--   architect_outbox_id bigint not null unique,
--   controller_outbox_id bigint not null unique,
--   architect_delivered_at timestamptz,
--   architect_outcome text check (btrim(architect_outcome) <> ''),
--   controller_delivered_at timestamptz,
--   controller_outcome text check (btrim(controller_outcome) <> ''),
--   primary key (project, issue, pod_uid),
--   check (architect_outbox_id <> controller_outbox_id),
--   check (coalesce(architect_outcome = 'delivered', false) = (architect_delivered_at is not null)),
--   check (coalesce(controller_outcome = 'delivered', false) = (controller_delivered_at is not null)),
--   check ((last_read_at is null) = (last_evidence is null)));
-- create table if not exists workspace_release_confirmations (
--   id bigserial primary key,
--   project text not null,
--   issue text not null,
--   pod_uid text not null check (pod_uid <> ''),
--   caller_kind text not null check (caller_kind in ('operator', 'controller')),
--   caller_session text not null default '',
--   confirmed_by text not null check (btrim(confirmed_by) <> ''),
--   source text not null default '',
--   reason text not null check (btrim(reason) <> ''),
--   confirmed_at timestamptz not null,
--   started_row bigint not null check (started_row >= 0),
--   turn_start timestamptz,
--   used_at timestamptz,
--   used_act text check (used_act in ('idle_release', 'left_pod_close', 'update_round')),
--   check ((used_at is null) = (used_act is null)),
--   check (caller_kind = 'controller' or caller_session = ''),
--   check (caller_kind = 'operator' or btrim(source) <> ''));
-- create unique index if not exists workspace_release_confirmations_fence on workspace_release_confirmations
--   (project, issue, pod_uid, started_row, coalesce(turn_start, '-infinity'::timestamptz));
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in (
--     'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
--     'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
--     'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point'
--   );
-- do $restore_tree_fence$
-- declare
--   fenced text;
-- begin
--   if to_regprocedure('legion_tree_fence()') is not null then
--     foreach fenced in array array['idle_release_declines', 'issue_pod_disks',
--       'workspace_no_reader_observations', 'workspace_release_confirmations'] loop
--       execute format('create or replace trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(''issue'', ''issue'')',
--         fenced || '_tree_fence', fenced);
--       execute format('create or replace trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
--         fenced || '_truncate_fence', fenced);
--     end loop;
--   end if;
-- end $restore_tree_fence$;
-- delete from schema_version where version = 20261224005449;
-- commit;

-- Retire these notices before checking for waiting work: no session needs to receive them.
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('workspace-kept', 'workspace-taken', 'workspace-no-reader');

-- Stop rows must precede their issue's suspension. Resolve roles to the claims that actually
-- hold the pod: a role name cannot identify a numbered or keyed claim.
with closes as (
  select id, issue, lower(project) as project, payload,
    nullif(payload->>'podUid', '') as pod_uid,
    coalesce(payload->>'turnStart', '0001-01-01T00:00:00Z') as turn_start
  from outbox b
  where kind = 'issue_bundle'
    and (coalesce((payload->>'close')::boolean, false)
      or coalesce(jsonb_array_length(payload->'closeRoles'), 0) > 0)
    -- New row IDs would put this close after work that still holds its pod. Check the live
    -- delivery predicate and leave held pods to the next ordinary close decision.
    and not exists (
      select 1 from outbox w where w.issue = b.issue
        and w.kind in ('supervise', 'notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'update_ask',
          'merge_queue_read', 'merge_queue_removal', 'conflict_confirm', 'merge_forward',
          'pull_request_link_read', 'pull_request_branch_read', 'agent_message')
        and not (w.kind = 'supervise' and coalesce(w.payload->>'news', '') = 'true')
        and not (w.kind = 'supervise' and w.payload->>'op' = 'start' and (
          w.awaits_pod_since is not null or (
            coalesce(w.payload->>'needsSlot', '') = 'true'
            and not exists (select 1 from slots s where s.issue = w.issue))))
        and not (w.kind in ('hook_prompt', 'cap_prompt', 'phase_ended') and not exists (
          select 1 from claims c where c.issue = w.issue and c.project = lower(w.project)
            and c.token = coalesce(w.payload->>'claim',
              'legion-' || c.project || '-' || lower(w.issue) || '-' || (w.payload->>'role'))
            and c.state not in ('queued', 'failed')))
    )
    and not exists (
      select 1 from production_checks p where p.issue = b.issue and p.closed_at is null and p.look_open
    )
    and not exists (
      select 1 from run_retros rr where rr.issue = b.issue and rr.opened_at is not null and rr.ended_at is null
    )
    and not exists (
      select 1 from project_pauses p where p.project = b.project and p.ended_at is null
    )
    -- A queued suspension suffices only if no live claim still needs a stop.
    and not exists (
      select 1 from outbox s where s.issue = b.issue and s.kind = 'issue_suspend'
        and not exists (
          select 1 from claims c where c.issue = b.issue and c.project = lower(b.project)
            and c.state not in ('queued', 'failed')
        )
    )
), effects as (
  select b.id, b.issue, 0 as stage, c.token, 'supervise' as kind,
    jsonb_strip_nulls(jsonb_build_object(
      'op', 'end_session', 'tree', b.payload->'tree', 'role', c.role,
      'claim', nullif(c.token, 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role),
      'generation', b.payload->'generation', 'turnStart', b.turn_start, 'podUid', b.pod_uid,
      'reason', b.issue || ' left the workflow, and its pod has had no activity for the quiet period')) as payload
  from closes b
  join claims c on c.project = b.project and c.issue = b.issue and (b.payload->'closeRoles') ? c.role
  where c.state not in ('queued', 'failed') and c.locator->>'runtime' = 'sandbox'
    and (b.pod_uid is null or c.locator->'sandbox'->>'podUid' = b.pod_uid)
  union all
  select b.id, b.issue, 1, '', 'issue_suspend', jsonb_strip_nulls(jsonb_build_object(
    'tree', b.payload->'tree', 'generation', b.payload->'generation',
    'treeGeneration', b.payload->'treeGeneration', 'turnStart', b.turn_start, 'podUid', b.pod_uid))
  from closes b
)
insert into outbox (kind, issue, payload, attempts, next_at, last_error)
select kind, issue, payload, 0, now(), '' from effects order by id, stage, token;

-- Keep an existing teardown and its release boundary. If only the check remains, reuse its
-- row ID so a start that followed the release remains outside the mark's row range.
with restored as (
  update outbox b
  set kind = 'issue_release',
    payload = jsonb_strip_nulls(jsonb_build_object(
      'tree', b.payload->'tree', 'generation', b.payload->'generation',
      'treeGeneration', b.payload->'treeGeneration', 'podUid', nullif(b.payload->>'podUid', ''))),
    attempts = 0, next_at = now(), last_error = '', lease_token = '', lease_until = null
  from issue_releases r
  where r.kind = 'unowned' and r.issue = b.issue and r.project = lower(b.project)
    and b.id = r.first_row and b.kind = 'issue_bundle' and r.generation = (b.payload->>'generation')::bigint
    and (b.payload->>'launcher')::boolean and not coalesce((b.payload->>'close')::boolean, false)
    and coalesce(jsonb_array_length(b.payload->'closeRoles'), 0) = 0
    and not exists (
      select 1 from outbox o where o.kind = 'issue_release' and o.issue = r.issue
        and o.id between r.first_row and r.last_row
    )
  returning r.project, r.issue, b.id
)
update issue_releases r set boundary_row = b.id, last_row = b.id
from restored b where r.project = b.project and r.issue = b.issue;

delete from outbox where kind = 'issue_bundle';

update pod_holds set ended = true
where not ended and reason in (
  'unpushed_work', 'workspace_unread', 'workspace_no_reader',
  'unowned_unpushed_work', 'unowned_workspace_unread', 'unowned_workspace_no_reader'
);

update pod_replacements
set record = record - array['at', 'role', 'head', 'changed', 'commits', 'count', 'failed', 'confirmed']
where record ?| array['at', 'role', 'head', 'changed', 'commits', 'count', 'failed', 'confirmed'];

drop table idle_release_declines;
drop table issue_pod_disks;
drop table workspace_no_reader_observations;
drop table workspace_release_confirmations;

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
    'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
    'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point'
  );
