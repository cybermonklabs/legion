-- 20261224115059_unowned_release_removed.up.sql — no release of a pod no claim owns.
--
-- The daemon no longer releases the pod of an issue whose every claim is queued or failed, and
-- no longer tears a pod down between the looks of a production check. Nothing marks a release,
-- runs a release's teardown (outbox kind issue_release) or records a released pod. This deletes
-- every queued issue_release row, and every queued workspace check (issue_bundle) that is not the
-- check of a left pod's close (one with `close` or `closeRoles`): only a release queued such a
-- check, and no executor of this release runs it. A release whose teardown was in flight keeps
-- whatever the runtime did before the stop; a later start of a claim of the issue makes its pod
-- again. It drops the tables only the release read and wrote: the marks (issue_releases), the
-- sessions a mark kept (issue_release_worker_sessions) and the records of released pods
-- (pod_releases). outbox_project_kind_due loses the kind issue_release, as record's
-- projectKindDueKinds does.
--
-- The release before reads and writes the three tables, so a rollback past this migration runs
-- its way back first, the last paragraph of this header (migrations.WayBack), with every daemon of
-- the database stopped. It makes each table again, empty and in the shape the release before
-- reads, with its indexes and the write fence's two triggers on each where the fence stands
-- (20261222035058_tree_fence, 20261223023410_worker_events_fence), puts back the predicate of
-- outbox_project_kind_due, and deletes this migration's version row, so a roll forward runs this
-- file again. The rows this deleted do not come back: the release before marks an idle pod again
-- on its next pass. Each statement runs again with no error.
--
-- begin;
-- create table if not exists issue_releases (
--   project text not null,
--   issue text not null,
--   generation bigint not null check (generation >= 0),
--   boundary_row bigint not null check (boundary_row > 0),
--   started_row bigint not null check (started_row >= 0),
--   role text not null,
--   marked_at timestamptz not null default now(),
--   first_row bigint not null check (first_row > 0),
--   last_row bigint not null check (last_row > 0),
--   id bigint generated always as identity unique,
--   kind text not null default 'idle' check (kind in ('idle', 'unowned')),
--   committed boolean not null default false,
--   turn_start timestamptz,
--   teardown text not null default 'reached' check (teardown in ('', 'reached')),
--   primary key (project, issue),
--   constraint issue_releases_row_range check (first_row <= boundary_row and boundary_row <= last_row),
--   constraint issue_releases_role_check check (
--     (kind = 'idle' and role ~ '^[a-z][a-z0-9-]{0,31}$' and role not in ('controller', 'sub-owner'))
--     or (kind = 'unowned' and role = '')));
-- create table if not exists issue_release_worker_sessions (
--   issue_release_id bigint not null references issue_releases (id) on delete cascade,
--   claim text not null,
--   role text not null,
--   session text not null,
--   primary key (issue_release_id, claim));
-- create table if not exists pod_releases (
--   id bigserial primary key,
--   project text not null,
--   issue text not null,
--   generation bigint not null default 0,
--   roles text not null default '',
--   at timestamptz not null,
--   bundle_bytes bigint not null default 0,
--   issue_release_id bigint,
--   claims text not null default '');
-- create index if not exists pod_releases_project_at on pod_releases (project, at desc);
-- create unique index if not exists pod_releases_one_per_issue_release on pod_releases (issue_release_id)
--   where issue_release_id is not null;
-- do $restore_tree_fence$
-- begin
--   if to_regprocedure('legion_tree_fence()') is not null then
--     create or replace trigger issue_releases_tree_fence after insert or update or delete on issue_releases
--       for each row execute function legion_tree_fence('issue', 'issue');
--     create or replace trigger issue_releases_truncate_fence before truncate on issue_releases
--       for each statement execute function legion_tree_fence();
--     create or replace trigger pod_releases_tree_fence after insert or update or delete on pod_releases
--       for each row execute function legion_tree_fence('issue', 'issue');
--     create or replace trigger pod_releases_truncate_fence before truncate on pod_releases
--       for each statement execute function legion_tree_fence();
--     create or replace trigger issue_release_worker_sessions_tree_fence after insert or update or delete on issue_release_worker_sessions
--       for each row execute function legion_tree_fence('claim', 'claim');
--     create or replace trigger issue_release_worker_sessions_truncate_fence before truncate on issue_release_worker_sessions
--       for each statement execute function legion_tree_fence();
--   end if;
-- end $restore_tree_fence$;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261224115059;
-- commit;
delete from outbox where kind = 'issue_release';
delete from outbox where kind = 'issue_bundle'
  and not coalesce((payload->>'close')::boolean, false)
  and coalesce(jsonb_array_length(payload->'closeRoles'), 0) = 0;

drop table if exists issue_release_worker_sessions;
drop table if exists pod_releases;
drop table if exists issue_releases;

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
