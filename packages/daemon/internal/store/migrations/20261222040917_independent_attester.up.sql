alter table plan_steps add column independent_agent text not null default '';
alter table step_starts
  add column owner_implementation_bases text[] not null default '{}',
  add column owner_implementation_session text not null default '';

create or replace function claim_agent_from_steps(claim_issue text, claim_token text) returns text language sql stable as $$
  select case when p.independent_agent = claim_name.agent or p.agent_key = ''
              then 'step:' || p.position || ':' || p.task else 'key:' || p.agent_key end
  from plan_steps p
  cross join lateral (select substring(claim_token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$') as agent) claim_name
  left join (select task, place, generation
      from step_starts
      where issue = claim_issue and claim = claim_token and kind = 'step'
      order by started_at desc nulls last, starts desc limit 1) s
    on p.generation = s.generation and p.task = s.task and p.position = s.place
  where p.issue = claim_issue and claim_name.agent <> ''
    and (p.independent_agent = claim_name.agent or (p.agent = claim_name.agent and p.agent_key <> 'owner'))
  order by s.place is not null desc, p.generation desc, p.task desc, p.position desc
  limit 1
$$;

create or replace function step_run_role(run_issue text, run_generation bigint, run_task text, run_kind text, run_place integer)
  returns text language sql stable as $$
  select case run_kind when 'merge' then 'merger' when 'retro' then 'implementer' else coalesce(
      (select case when step.agent_key = 'owner' and step.independent_agent = '' then 'architect' else step.role end
        from plan_steps step
        where step.issue = run_issue and step.generation = run_generation and step.task = run_task and step.position = run_place),
      case when run_task = 'default' and not exists (select 1 from issue_plans plan
          where plan.issue = run_issue and plan.generation = run_generation)
        then (array['planner', 'implementer', 'tester', 'reviewer', 'architect'])[run_place] end,
      '') end
$$;
