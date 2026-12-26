-- Remove the queued writes for issue branches, sibling pull requests and individual task copies.
-- Retag queued ancestry reads in place, preserving their positions and attempts.
-- Remove branch preparation for implementation tasks here. The next migration removes every
-- remaining preparation row.
--
-- Keep 'join' legal in step_wait so the workflow can settle saved waits without writing a branch.
--
-- The deleted outbox rows are kept whole in daemon_task_writes_removed, which only the way back
-- reads: the preceding release starts an implementation task's join from its row's saved heads,
-- and a rebuilt row would read newer branch tips.
--
-- Run the way back for the release that stops writing git for tasks with every daemon sharing
-- the database stopped. It recreates branch_refusals and close_comments empty with their tree
-- fences, restores the due index predicate, puts back the deleted issue_branch, task_branch,
-- task_pull_requests_close, task_copy_remove and unsent branch-refused, task-join-failed and
-- base-merged rows, and retags queued ancestry reads for the old decoder. A store that applied
-- an earlier text of this migration kept no rows, and its way back restores none. An earlier
-- daemon sees started tasks with no join wait and with the inputs recorded when the new release
-- started them.
--
-- begin;
-- do $$
-- declare
--   kept_columns text;
-- begin
--   if to_regclass('daemon_task_writes_removed') is null then
--     return;
--   end if;
--   select string_agg(quote_ident(column_name), ', ' order by ordinal_position) into kept_columns
--   from information_schema.columns
--   where table_schema = current_schema() and table_name = 'outbox' and is_generated = 'NEVER'
--     and not (is_identity = 'YES' and identity_generation = 'ALWAYS');
--   execute format('insert into outbox (%s) select %s from daemon_task_writes_removed', kept_columns, kept_columns);
-- end;
-- $$;
-- drop table if exists daemon_task_writes_removed;
-- create table if not exists branch_refusals (
--   issue text not null references issues (key) on delete cascade,
--   generation bigint not null check (generation >= 1),
--   row_id bigint not null,
--   branch_write text not null check (branch_write in ('create', 'move')),
--   kind text not null check (btrim(kind) <> ''),
--   reason text not null,
--   refused_at timestamptz not null,
--   primary key (issue, generation));
-- create table if not exists close_comments (
--   key text primary key check (key ~ '^[0-9a-f]{64}$'),
--   issue text not null references issues (key) on delete cascade,
--   repo text not null check (btrim(repo) <> ''),
--   number integer not null check (number > 0),
--   body_digest text not null check (body_digest ~ '^[0-9a-f]{64}$'),
--   marker text not null check (marker ~ '^[0-9a-f]{16}$'),
--   attempted_at timestamptz,
--   posted_at timestamptz,
--   comment_id bigint check (comment_id > 0));
-- create index if not exists close_comments_issue on close_comments (issue);
-- create or replace trigger branch_refusals_tree_fence after insert or update or delete on branch_refusals
--   for each row execute function legion_tree_fence('issue', 'issue');
-- create or replace trigger branch_refusals_truncate_fence before truncate on branch_refusals
--   for each statement execute function legion_tree_fence();
-- create or replace trigger close_comments_tree_fence after insert or update or delete on close_comments
--   for each row execute function legion_tree_fence('issue', 'issue');
-- create or replace trigger close_comments_truncate_fence before truncate on close_comments
--   for each statement execute function legion_tree_fence();
-- update outbox set kind = 'task_branch', payload = payload || '{"readAttestations":true}'::jsonb
--   where kind = 'task_attestation_read';
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'issue_branch', 'task_branch', 'task_pull_requests_close', 'task_copy_remove',
--     'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point');
-- delete from schema_version where version = 20261224031636;
-- commit;

update outbox set kind = 'task_attestation_read', payload = payload - 'readAttestations' - 'heads'
  where kind = 'task_branch' and payload->>'readAttestations' = 'true';

create table daemon_task_writes_removed as select * from outbox o
  where (o.kind = 'task_branch' and not exists (
      select 1 from plan_tasks t
      where t.issue = o.issue and t.generation::text = o.payload->>'generation' and t.task = o.payload->>'task'
        and not exists (select 1 from plan_steps s
          where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.type = 'implementation')))
    or o.kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
    or (o.kind in ('notice', 'controller_notice') and o.payload->>'kind' in ('branch-refused', 'task-join-failed', 'base-merged'));

delete from outbox o where o.kind = 'task_branch' and not exists (
  select 1 from plan_tasks t
  where t.issue = o.issue and t.generation::text = o.payload->>'generation' and t.task = o.payload->>'task'
    and not exists (select 1 from plan_steps s
      where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.type = 'implementation'));

delete from outbox where kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
  or (kind in ('notice', 'controller_notice') and payload->>'kind' in ('branch-refused', 'task-join-failed', 'base-merged'));

drop table branch_refusals;
drop table close_comments;

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_branch', 'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
