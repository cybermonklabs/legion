-- A plan step's place is the place every run of it names (step_starts.place, record.PlanStep.Place),
-- which a later version that keeps the step keeps when it moves the step to another position, so the
-- step's open attempt and earlier runs stay its own; a step a version adds takes a place no step of
-- the task held. A null place is the step's position: every row an earlier release wrote, and every
-- step no version moved. step_run_role reads the step a run names by that place, and
-- plan_step_place gives the place of the step at a position, for the statements that join a task's
-- position with a run's place.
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
-- drop function if exists plan_step_place(text, bigint, text, integer);
-- alter table plan_steps drop column if exists place;

alter table plan_steps add column place integer check (place >= 1);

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
