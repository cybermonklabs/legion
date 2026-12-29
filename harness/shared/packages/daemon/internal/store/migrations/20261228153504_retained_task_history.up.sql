-- begin;
-- do $restore$
-- begin
--   if not exists (select 1 from schema_version where version = 20261228153504) then
--     return;
--   end if;
--   drop view retained_tasks, retained_phases, retained_runs, retained_roles;
--   alter table plan_tasks add column position integer, add column join_reported integer[], add column join_return_to integer;
--   update plan_tasks set position = (progress).position, join_reported = (progress).join_reported,
--     join_return_to = (progress).join_return_to;
--   alter table plan_tasks drop column progress,
--     alter column position set not null, alter column position set default 0,
--     alter column join_reported set not null, alter column join_reported set default '{}',
--     alter column join_return_to set not null, alter column join_return_to set default 0;
--   alter table plan_tasks add constraint plan_tasks_position_check check (position >= 0),
--     add constraint plan_tasks_place_check check ((running_kind = 'step') = (position >= 1)),
--     add constraint plan_tasks_join_return_to_check check (join_return_to >= 0),
--     add constraint plan_tasks_hold_origin_unknown_check check (not hold_origin_unknown
--       or (state in ('held', 'stopped') and running_kind = '' and position = 0 and hold_reason <> 'children'));
--   alter table phases add column step_task text, add column step_place integer;
--   update phases set step_task = (source).step_task, step_place = (source).step_place;
--   alter table phases drop column source, alter column step_task set default '', alter column step_place set default 0;
--   alter table phases add primary key (issue, role, step_task, step_place);
--   alter table step_starts add column place integer, add column starts bigint;
--   update step_starts set place = (attempt).place, starts = (attempt).starts;
--   alter table step_starts drop column attempt;
--   alter table step_starts add primary key (issue, generation, task, kind, place, starts),
--     add constraint step_starts_starts_check check (starts >= 0),
--     add constraint step_starts_check check (case when kind = 'step' then place >= 1 else place = 0 end);
--   create unique index step_starts_open_run on step_starts (issue, task, kind, place) where run = 'open';
--   alter table retained_task_roles rename to plan_steps;
--   if exists (select from pg_trigger where tgrelid = 'plan_steps'::regclass and tgname = 'retained_task_roles_tree_fence') then
--     alter trigger retained_task_roles_tree_fence on plan_steps rename to plan_steps_tree_fence;
--     alter trigger retained_task_roles_truncate_fence on plan_steps rename to plan_steps_truncate_fence;
--   end if;
--   alter table plan_steps add column position integer, add column together boolean;
--   update plan_steps set position = (member).position, together = (member).together;
--   alter table plan_steps drop column member, alter column together set not null, alter column together set default false;
--   alter table plan_steps add primary key (issue, generation, task, position),
--     add constraint plan_steps_position_check check (position >= 1),
--     add constraint plan_steps_together_check check (not together or position > 1);
--   drop type retained_progress, retained_phase_source, retained_attempt, retained_member;
--   delete from schema_version where version = 20261228153504;
-- create or replace function step_run_role(run_issue text, run_generation bigint, run_task text, run_kind text, run_place integer)
--   returns text language sql stable as $$
--   select case run_kind when 'merge' then 'merger' when 'retro' then 'implementer' else coalesce(
--       (select case when step.agent_key = 'owner' then 'architect' else step.role end from plan_steps step
--         where step.issue = run_issue and step.generation = run_generation and step.task = run_task and step.position = run_place),
--       case when run_task = 'default' and not exists (select 1 from issue_plans plan
--           where plan.issue = run_issue and plan.generation = run_generation)
--         then (array['planner', 'implementer', 'tester', 'reviewer', 'architect'])[run_place] end,
--       '') end
-- $$;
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
-- $$;
-- end $restore$;
-- commit;

do $$
declare
  other text;
begin
  if to_regprocedure('capture_task_workflow_imports()') is null then
    return;
  end if;
  lock table issues, daemon_boot, leader, issue_plans, pull_requests, experiment_assignments, root_asks,
    task_attestations, core_live_obligations, claims, pending_task_deliveries, outbox,
    task_workflow_imports, task_workflow_import_reports, task_workflow_continuations in share row exclusive mode;
  lock table plan_tasks, plan_steps, phases, step_starts in access exclusive mode;
  for other in
    select project from (select project from issues union select project from daemon_boot union select project from leader) p
    where project <> coalesce(current_setting('legion.migrating_project', true), '') order by project
  loop
    if not pg_try_advisory_xact_lock(hashtextextended('legion.daemon:' || other, 0)) then
      raise exception 'Project % still holds this database. Stop its earlier daemon before converting the shared task schema.', other;
    end if;
  end loop;
  perform capture_task_workflow_imports();
  if to_regclass('task_branch_rows_removed') is not null then
    with owed as (
      select b.issue, jsonb_agg(to_jsonb(b) order by b.id) as rows
      from task_branch_rows_removed b
      join plan_tasks t on t.issue = b.issue and t.task = b.payload->>'task'
        and t.generation::text = b.payload->>'generation' and t.join_attempt::text = b.payload->>'attempt'
      join issues i on i.key = t.issue and i.generation = t.generation
      where t.state = 'running' and t.step_wait = 'join'
        and not exists (select from outbox o where o.id = b.id)
      group by b.issue
    )
    update task_workflow_imports i set legacy = jsonb_set(i.legacy, '{outbox}', (
      select jsonb_agg(v order by (v->>'id')::bigint) from jsonb_array_elements((i.legacy->'outbox') || owed.rows) v
    )) from owed where i.issue = owed.issue and i.payload is null and i.receipt is null and i.imported_at is null
      and not exists (select from task_workflow_import_reports r where r.issue = i.issue);
  end if;
end $$;

create type retained_progress as (position integer, join_reported integer[], join_return_to integer);
create type retained_phase_source as (step_task text, step_place integer);
create type retained_attempt as (place integer, starts bigint);
create type retained_member as (position integer, together boolean);

alter table plan_tasks add column progress retained_progress;
update plan_tasks set progress = row(position, join_reported, join_return_to);
alter table plan_tasks drop column position, drop column join_reported, drop column join_return_to,
  alter column progress set not null, alter column progress set default row(0, '{}'::integer[], 0)::retained_progress,
  add constraint retained_progress_complete check (progress is not null),
  add constraint retained_progress_position check ((progress).position >= 0 and (progress).join_return_to >= 0),
  add constraint retained_progress_kind check ((running_kind = 'step') = ((progress).position >= 1)),
  add constraint retained_progress_hold check (not hold_origin_unknown
    or (state in ('held', 'stopped') and running_kind = '' and (progress).position = 0 and hold_reason <> 'children'));

alter table phases add column source retained_phase_source;
update phases set source = row(step_task, step_place);
alter table phases drop column step_task, drop column step_place,
  alter column source set default row('', 0)::retained_phase_source,
  add constraint retained_phase_complete check (source is not null);
alter table phases add primary key (issue, role, source);

alter table step_starts add column attempt retained_attempt;
update step_starts set attempt = row(place, starts);
alter table step_starts drop column place, drop column starts,
  add constraint retained_attempt_complete check (attempt is not null),
  add constraint retained_attempt_valid check ((attempt).starts >= 0 and
    case when kind = 'step' then (attempt).place >= 1 else (attempt).place = 0 end);
alter table step_starts add primary key (issue, generation, task, kind, attempt);
create unique index step_starts_open_run on step_starts (issue, task, kind, ((attempt).place)) where run = 'open';

alter table plan_steps rename to retained_task_roles;
do $$
begin
  if exists (select from pg_trigger where tgrelid = 'retained_task_roles'::regclass and tgname = 'plan_steps_tree_fence') then
    alter trigger plan_steps_tree_fence on retained_task_roles rename to retained_task_roles_tree_fence;
    alter trigger plan_steps_truncate_fence on retained_task_roles rename to retained_task_roles_truncate_fence;
  end if;
end $$;
alter table retained_task_roles add column member retained_member;
update retained_task_roles set member = row(position, together);
alter table retained_task_roles drop column position, drop column together,
  alter column member set not null, add constraint retained_member_complete check (member is not null),
  add constraint plan_steps_position_check check ((member).position >= 1),
  add constraint plan_steps_together_check check (not (member).together or (member).position > 1);
create unique index retained_task_roles_member on retained_task_roles (issue, generation, task, ((member).position));

create view retained_roles as select issue, generation, task, (member).position, role, type, agent_key, agent, (member).together
  from retained_task_roles;
create view retained_tasks as select t.*, (progress).* from plan_tasks t;
create view retained_phases as select p.*, (source).* from phases p;
create view retained_runs as select r.*, (attempt).* from step_starts r;

create or replace function step_run_role(run_issue text, run_generation bigint, run_task text, run_kind text, run_place integer)
  returns text language sql stable as $$
  select case run_kind when 'merge' then 'merger' when 'retro' then 'implementer' else coalesce(
      (select case when step.agent_key = 'owner' then 'architect' else step.role end from retained_roles step
        where step.issue = run_issue and step.generation = run_generation and step.task = run_task and step.position = run_place),
      case when run_task = 'default' and not exists (select 1 from issue_plans plan
          where plan.issue = run_issue and plan.generation = run_generation)
        then (array['planner', 'implementer', 'tester', 'reviewer', 'architect'])[run_place] end,
      '') end
$$;
create or replace function claim_agent_from_steps(claim_issue text, claim_token text) returns text language sql stable as $$
  select case when p.agent_key <> '' then 'key:' || p.agent_key else 'step:' || p.position || ':' || p.task end
  from retained_roles p
  left join (select task, place, generation
      from retained_runs
      where issue = claim_issue and claim = claim_token and kind = 'step'
      order by started_at desc nulls last, starts desc limit 1) s
    on p.generation = s.generation and p.task = s.task and p.position = s.place
  where p.issue = claim_issue and p.agent_key <> 'owner' and p.agent <> ''
    and p.agent = substring(claim_token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$')
  order by s.place is not null desc, p.generation desc, p.task desc, p.position desc
  limit 1
$$;
