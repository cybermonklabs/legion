-- The daemon no longer creates or moves issue branches, closes other tasks' pull requests,
-- or removes individual task copies. It no longer prepares a branch for a task with an
-- implementation step. A task with no such step still needs daemon preparation for the
-- automatic pull request; its queued preparation and join columns stay. A queued ancestry
-- read is not a branch write. Retag it in place, preserving its position and attempt.
--
-- Keep 'join' legal in step_wait. The workflow settles carried implementation-task waits
-- without a branch write and starts them when their inputs and child holds permit.
--
-- Run the way back for the release that stops writing git for tasks with every daemon sharing
-- the database stopped. It recreates branch_refusals and close_comments empty with their tree
-- fences, restores the due index predicate and retags queued ancestry reads for the old decoder.
-- The deleted issue_branch, task_branch writes, task_pull_requests_close, task_copy_remove and unsent
-- branch-refused, task-join-failed and base-merged notices do not return. An earlier daemon
-- can create an issue branch again on the next admission or gate opening. It sees started
-- tasks with no join wait and with the inputs recorded when the new release started them.
--
-- begin;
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
-- delete from schema_version where version = 20261223110655;
-- commit;

update outbox set kind = 'task_attestation_read', payload = payload - 'readAttestations' - 'heads'
  where kind = 'task_branch' and payload->>'readAttestations' = 'true';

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
