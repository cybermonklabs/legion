-- An integration task's testing and review steps attest the work selected by this list.
-- A null or empty list attests no other task. Existing plans keep the implementation inputs
-- reached through their needs, so upgrading does not change which passes their steps require.
--
-- The release before this one names each plan_tasks column it reads and writes, so it boots
-- with this column in place but reads the targets from needs. The way back compares those
-- targets with the effective stored list for each task with no implementation step.
-- Pause routine plan registration and clear the blockers with the current daemons running,
-- as docs/rollbacks/20261221101726_plan_task_attests.md describes. After an issue leaves the
-- workflow, a newer plan from an earlier owner can hide a generation-zero plan that a fresh
-- run would take. Check the issues in the runbook's saved list before requesting a fresh run.
-- Run the way back with every daemon on the database stopped.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema()
--       and table_name = 'plan_tasks' and column_name = 'attests') then
--     if exists (
--       select 1 from plan_tasks selected
--       where not exists (
--           select 1 from plan_steps s
--           where s.issue = selected.issue and s.generation = selected.generation
--             and s.task = selected.task and s.type = 'implementation'
--         )
--         and array(
--           select named.task
--           from unnest(coalesce(selected.attests, '{}')) with ordinality named(task, position)
--           where exists (
--             select 1 from plan_steps s
--             where s.issue = selected.issue and s.generation = selected.generation
--               and s.task = named.task and s.type = 'implementation'
--           )
--           order by named.position
--         ) <> array(
--           with recursive reachable(task) as (
--             select unnest(selected.needs)
--             union
--             select unnest(input.needs)
--             from reachable r
--             join plan_tasks input on input.issue = selected.issue and input.generation = selected.generation
--               and input.task = r.task
--             where not exists (
--               select 1 from plan_steps s
--               where s.issue = input.issue and s.generation = input.generation
--                 and s.task = input.task and s.type = 'implementation'
--             )
--           )
--           select r.task from reachable r
--           where exists (
--             select 1 from plan_steps s
--             where s.issue = selected.issue and s.generation = selected.generation
--               and s.task = r.task and s.type = 'implementation'
--           )
--           order by r.task
--         )
--         and (
--           (
--             exists (select 1 from issues i where i.key = selected.issue and i.generation = selected.generation)
--             and exists (
--               select 1 from plan_tasks unfinished
--               where unfinished.issue = selected.issue and unfinished.generation = selected.generation
--                 and unfinished.state not in ('done', 'left')
--             )
--           )
--           or (selected.generation = 0 and not exists (
--             select 1 from issue_plans zero
--             join issue_plans later on later.issue = zero.issue and later.generation > 0
--               and later.given_at >= zero.given_at
--             where zero.issue = selected.issue and zero.generation = 0
--               and zero.version = (select max(version) from issue_plans v where v.issue = zero.issue and v.generation = 0)
--           ))
--           or exists (
--             select 1 from issues i
--             where i.key = selected.issue and i.phase in ('admitted', 'awaiting_person')
--           )
--         )
--     ) then
--       raise exception 'finish or cancel plans whose attestation targets change on rollback';
--     end if;
--   end if;
-- end $$;
-- alter table plan_tasks drop column if exists attests;
-- delete from schema_version where version = 20261221101726;
-- commit;
alter table plan_tasks add column attests text[];

-- UNION visits each input once, even where paths meet or a stored needs graph has a cycle.
update plan_tasks selected
set attests = array(
  with recursive reachable(task) as (
    select unnest(selected.needs)
    union
    select unnest(input.needs)
    from reachable r
    join plan_tasks input on input.issue = selected.issue and input.generation = selected.generation
      and input.task = r.task
    where not exists (
      select 1 from plan_steps s
      where s.issue = input.issue and s.generation = input.generation
        and s.task = input.task and s.type = 'implementation'
    )
  )
  select r.task from reachable r
  where exists (
    select 1 from plan_steps s
    where s.issue = selected.issue and s.generation = selected.generation
      and s.task = r.task and s.type = 'implementation'
  )
  order by r.task
)
where not exists (
  select 1 from plan_steps s
  where s.issue = selected.issue and s.generation = selected.generation
    and s.task = selected.task and s.type = 'implementation'
);
