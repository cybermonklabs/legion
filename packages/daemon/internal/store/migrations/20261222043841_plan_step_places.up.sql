-- A plan step's place is the place every run of it names (step_starts.place, record.PlanStep.Place),
-- which a later version that keeps the step keeps when it moves the step to another position, so the
-- step's open attempt and earlier runs stay its own; a step a version adds takes a place no step of
-- the task held. A null place is the step's position: every row an earlier release wrote, and every
-- step of a task no version revised. step_run_role and claim_agent_from_steps read the step a run
-- names by that place, and plan_step_place gives the place of the step at a position, for the
-- statements that join a task's position with a run's place.
--
-- plan_steps.next is the definition a later version gave a step whose attempt runs under another
-- role (role, type, agent_key, agent): the step keeps the running attempt's definition until that
-- run ends, and the run's end writes next over it (record.Store.EndRun), so the attempt completes
-- under its own role and the step's next attempt takes the new one. plan_tasks.joins_needs marks a
-- running task a later version gave a need it has not joined: its next step's start waits for that
-- need and goes through the join of its needs, and the join's end clears it.
--
-- create or replace function step_run_role(run_issue text, run_generation bigint, run_task text, run_kind text, run_place integer)
--   returns text language sql stable as $$
--   select case run_kind when 'merge' then 'merger' when 'retro' then 'implementer' else coalesce(
--       (select case when step.agent_key = 'owner' then 'architect' else step.role end from plan_steps step
--         where step.issue = run_issue and step.generation = run_generation and step.task = run_task and step.position = run_place),
--       case when run_task = 'default' and not exists (select 1 from issue_plans plan
--           where plan.issue = run_issue and plan.generation = run_generation)
--         then (array['planner', 'implementer', 'tester', 'reviewer', 'architect'])[run_place] end,
--       '') end
--   $$;
-- create or replace function claim_agent_from_steps(claim_issue text, claim_token text) returns text language sql stable as $$
--   select case when p.agent_key <> '' then 'key:' || p.agent_key else 'step:' || p.position || ':' || p.task end
--   from plan_steps p
--   left join (select task, place, generation
--       from step_starts
--       where issue = claim_issue and claim = claim_token and kind = 'step'
--       order by started_at desc nulls last, starts desc limit 1) s
--     on p.generation = s.generation and p.task = s.task and p.position = s.place
--   where p.issue = claim_issue and p.agent_key <> 'owner' and p.agent <> ''
--     and p.agent = substring(claim_token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$')
--   order by s.place is not null desc, p.generation desc, p.task desc, p.position desc
--   limit 1
--   $$;
-- drop function if exists plan_step_place(text, bigint, text, integer);
-- alter table plan_tasks drop column if exists joins_needs;
-- alter table plan_steps drop column if exists next;
-- alter table plan_steps drop column if exists place;

alter table plan_steps add column place integer check (place >= 1);
alter table plan_steps add column next jsonb;
alter table plan_tasks add column joins_needs boolean not null default false;

create function plan_step_place(step_issue text, step_generation bigint, step_task text, step_position integer)
  returns integer language sql stable as $$
  select coalesce((select coalesce(step.place, step.position) from plan_steps step
      where step.issue = step_issue and step.generation = step_generation and step.task = step_task
        and step.position = step_position), step_position)
$$;

create or replace function step_run_role(run_issue text, run_generation bigint, run_task text, run_kind text, run_place integer)
  returns text language sql stable as $$
  select case run_kind when 'merge' then 'merger' when 'retro' then 'implementer' else coalesce(
      (select case when step.agent_key = 'owner' then 'architect' else step.role end from plan_steps step
        where step.issue = run_issue and step.generation = run_generation and step.task = run_task
          and coalesce(step.place, step.position) = run_place),
      case when run_task = 'default' and not exists (select 1 from issue_plans plan
          where plan.issue = run_issue and plan.generation = run_generation)
        then (array['planner', 'implementer', 'tester', 'reviewer', 'architect'])[run_place] end,
      '') end
$$;

create or replace function claim_agent_from_steps(claim_issue text, claim_token text) returns text language sql stable as $$
  select case when p.agent_key <> '' then 'key:' || p.agent_key else 'step:' || p.position || ':' || p.task end
  from plan_steps p
  left join (select task, place, generation
      from step_starts
      where issue = claim_issue and claim = claim_token and kind = 'step'
      order by started_at desc nulls last, starts desc limit 1) s
    on p.generation = s.generation and p.task = s.task and coalesce(p.place, p.position) = s.place
  where p.issue = claim_issue and p.agent_key <> 'owner' and p.agent <> ''
    and p.agent = substring(claim_token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$')
  order by s.place is not null desc, p.generation desc, p.task desc, p.position desc
  limit 1
$$;
