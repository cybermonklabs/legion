-- Run the way back with every daemon stopped. It restores the empty inspection tables, an empty
-- claims.update_head and the earlier index predicate; it restores no retired row or hold streak.
-- See docs/rollbacks/20261226031330_no_sandbox_check.md.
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
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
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
-- alter table claims add column if not exists update_head text not null default '';
-- delete from schema_version where version = 20261226031330;
-- commit;

drop table idle_release_declines;
drop table issue_pod_disks;
drop table workspace_no_reader_observations;
drop table workspace_release_confirmations;

alter table claims drop column update_head;

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
