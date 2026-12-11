-- Freeze PR presence on the actual last-step run. Carried tasks keep a pointer
-- to that original run. Fresh copies carry no decision. Existing worker roles
-- remain immutable, and only future starts use the owner/retro role rule below.
--
-- A task already past its last step recovers its decision from the PR record at
-- upgrade. A PR changed before upgrade cannot be reconstructed. Older releases
-- leave these nullable columns alone. Their later starts have no decision.
--
-- Finish or park unsupported tasks and apply the project-local queued-row
-- cleanup in docs/rollbacks/sections/rolling-back-the-release-whose-owner-does-a-step-of-any-role.md
-- before pinning an earlier release.
--
-- begin;
-- -- Keep the nullable decision and task pointer for the roll forward.
-- commit;
alter table step_starts add column passed_with_pull_request boolean;
alter table plan_tasks add column last_pass_generation bigint,
  add column last_pass_place integer,
  add column last_pass_starts bigint,
  add constraint plan_tasks_last_pass_shape check (
    (last_pass_generation is null and last_pass_place is null and last_pass_starts is null) or
    (last_pass_generation is not null and last_pass_place is not null and last_pass_starts is not null
      and last_pass_place > 0 and last_pass_starts >= 0));

update step_starts r set passed_with_pull_request = exists (
  select 1 from pull_requests pr where pr.issue = r.issue and pr.branch = r.branch
)
from plan_tasks t
where t.issue = r.issue and r.generation <= t.generation and t.task = r.task
  and t.running_kind in ('retro', 'merge')
  and r.kind = 'step'
  and r.place = (select max(s.position) from plan_steps s
    where s.issue = t.issue and s.generation = t.generation and s.task = t.task)
  and r.starts = (select max(last.starts) from step_starts last
    where last.issue = r.issue and last.task = r.task and last.kind = r.kind and last.place = r.place);

update plan_tasks t set last_pass_generation = r.generation, last_pass_place = r.place, last_pass_starts = r.starts
from step_starts r
where t.issue = r.issue and t.task = r.task and r.generation <= t.generation
  and t.running_kind in ('retro', 'merge') and r.kind = 'step' and r.passed_with_pull_request is not null
  and r.place = (select max(s.position) from plan_steps s
    where s.issue = t.issue and s.generation = t.generation and s.task = t.task)
  and r.starts = (select max(last.starts) from step_starts last
    where last.issue = r.issue and last.task = r.task and last.kind = r.kind and last.place = r.place);

create or replace function step_run_role(run_issue text, run_generation bigint, run_task text, run_kind text, run_place integer)
  returns text language sql stable as $$
  select case run_kind
    when 'merge' then 'merger'
    when 'retro' then coalesce(
      (select case when s.agent_key = 'owner' then 'architect' else s.role end from plan_steps s
        where s.issue = run_issue and s.generation = run_generation and s.task = run_task and s.type = 'implementation'
        order by s.position desc limit 1),
      case when not exists (select 1 from issue_plans p where p.issue = run_issue and p.generation = run_generation)
        then 'implementer' else 'architect' end)
    else coalesce(
      (select case when s.agent_key = 'owner' then 'architect' else s.role end from plan_steps s
        where s.issue = run_issue and s.generation = run_generation and s.task = run_task and s.position = run_place),
      case when run_task = 'default' and not exists (select 1 from issue_plans p
          where p.issue = run_issue and p.generation = run_generation)
        then (array['planner', 'implementer', 'tester', 'reviewer', 'architect'])[run_place] end, '') end
$$;
