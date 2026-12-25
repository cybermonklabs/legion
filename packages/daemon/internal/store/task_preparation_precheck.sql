-- Run before the migration that removes daemon task preparation. Each task counts once.
select 'pull request preparation required' as check_name, count(*) as blocked_tasks
from plan_tasks t
join issue_plans p on (p.issue, p.generation, p.version) = (t.issue, t.generation, t.plan_version)
left join issues i on i.key = t.issue
where p.source = 'owner'
  and (t.generation = 0 or (t.generation = i.generation and i.phase <> 'done'))
  and t.state in ('waiting', 'running', 'held', 'stopped')
  and exists (
    select 1 from plan_steps r
    where (r.issue, r.generation, r.task) = (t.issue, t.generation, t.task)
      and (r.role in ('tester', 'reviewer', 'acceptance') or cardinality(t.needs) > 1 or t.merges
        or not exists (
          select 1 from plan_tasks downstream
          where (downstream.issue, downstream.generation) = (t.issue, t.generation)
            and t.task = any(downstream.needs)))
      and not exists (
        select 1 from plan_steps w
        where (w.issue, w.generation, w.task) = (r.issue, r.generation, r.task)
        and w.role = 'implementer' and (r.role not in ('tester', 'reviewer', 'acceptance') or w.position < r.position)))
  and (not exists (
    select 1 from step_starts s
    where (s.issue, s.generation, s.task) = (t.issue, t.generation, t.task)
      and s.kind = 'step' and s.started_at is not null)
    or (t.step_wait = 'join' and not exists (
      select 1 from pull_requests pr
      where (pr.issue, pr.generation, pr.branch) = (t.issue, t.generation, t.branch)
        and pr.state = 'open' and pr.head_sha ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$'
        and (not t.start_pull_known or (lower(pr.repo), pr.number) = (lower(t.start_pull_repo), t.start_pull_number)))));
