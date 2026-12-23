-- 20261223110744_task_preparation_removed.up.sql — remove the daemon's task preparation rows.
--
-- 20261223110655 retagged pending ancestry reads as task_attestation_read. Leave those rows
-- untouched. The heads checkpoint lived in the deleted writer rows, not in a separate table.
-- Keep the 'join' wait and its attempt legal so the workflow can recover tasks that were waiting.
-- Do not remove preparation while an unstarted owner-plan task still needs it to read a pull
-- request, merge, or join several inputs. A reader awaiting a saved restart needs an open pull
-- request. Check task_preparation_precheck.sql and clear affected plans on the earlier
-- release as described in docs/rollbacks/20261223110744_task_preparation_removed.md.
--
-- Run the way back with every daemon sharing this database stopped. It restores the previous
-- due index. It does not requeue deleted writes or retag the ancestry reads: the preceding release
-- already understands task_attestation_read.
--
-- begin;
-- drop index outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_branch', 'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261223110744;
-- commit;

do $$
declare
  blocked record;
begin
  select t.issue, t.generation, t.task, r.role, r.position into blocked
  from plan_tasks t
  join issue_plans p on (p.issue, p.generation, p.version) = (t.issue, t.generation, t.plan_version)
  left join issues i on i.key = t.issue
  join plan_steps r on (r.issue, r.generation, r.task) = (t.issue, t.generation, t.task)
  where p.source = 'owner'
    and (t.generation = 0 or (t.generation = i.generation and i.phase <> 'done'))
    and t.state in ('waiting', 'running', 'held', 'stopped')
    and (r.role in ('tester', 'reviewer', 'acceptance') or cardinality(t.needs) > 1 or t.merges
      or not exists (
        select 1 from plan_tasks downstream
        where (downstream.issue, downstream.generation) = (t.issue, t.generation)
          and t.task = any(downstream.needs)))
    and not exists (
      select 1 from plan_steps w
      where (w.issue, w.generation, w.task) = (r.issue, r.generation, r.task)
        and w.role = 'implementer' and (r.role not in ('tester', 'reviewer', 'acceptance') or w.position < r.position))
    and (not exists (
      select 1 from step_starts s
      where (s.issue, s.generation, s.task) = (t.issue, t.generation, t.task)
        and s.kind = 'step' and s.started_at is not null)
      or (t.step_wait = 'join' and not exists (
        select 1 from pull_requests pr
        where (pr.issue, pr.generation, pr.branch) = (t.issue, t.generation, t.branch)
          and pr.state = 'open' and pr.head_sha ~* '^([0-9a-f]{40}|[0-9a-f]{64})$'
          and (not t.start_pull_known or (lower(pr.repo), pr.number) = (lower(t.start_pull_repo), t.start_pull_number)))))
  order by t.issue, t.generation, t.task, r.position
  limit 1;
  if found then
    raise exception 'pull request preparation required: issue %, generation %, task %, step % (%). Register a plan with an implementer before this step on the earlier release',
      blocked.issue, blocked.generation, blocked.task, blocked.position, blocked.role;
  end if;
end;
$$;

delete from outbox where kind = 'task_branch';

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
