-- Testing and review steps can attest other implementing tasks named in attests.
-- Existing tasks with no implementation step keep the targets reached through needs.
-- attests_from_needs marks those lists so that a plan version which omits attests keeps them.
--
-- The release before this one names each plan_tasks column it reads and writes, so it boots
-- with these columns in place but reads targets from needs for tasks with no implementation step.
-- The way back compares only other tasks because an implementing task attests itself on both releases.
-- Pause routine plan registration and clear the blockers with the current daemons running,
-- as docs/rollbacks/20261221101726_plan_task_attests.md describes. After an issue leaves the
-- workflow, a newer plan from an earlier owner can hide a generation-zero plan that a fresh
-- run would take. Check the issues in the runbook's saved list before requesting a fresh run.
-- Run the way back with every daemon on the database stopped.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema()
--       and table_name = 'plan_tasks' and column_name = 'attestation_replay_place') then
--     if exists (
--       select 1 from plan_tasks replay
--       join issues i on i.key = replay.issue and i.generation = replay.generation
--       where replay.state not in ('done', 'left') and replay.attestation_replay_place <> 0
--     ) then
--       raise exception 'finish or cancel active attestation replays before rollback';
--     end if;
--   end if;
--   if exists (select 1 from information_schema.columns where table_schema = current_schema()
--       and table_name = 'plan_tasks' and column_name = 'attempt_attests') then
--     if exists (
--       select 1 from plan_tasks selected
--       join issues i on i.key = selected.issue and i.generation = selected.generation
--       where selected.state in ('running', 'held', 'passed')
--         and selected.attempt_attests is not null
--         and exists (
--           select 1 from unnest(selected.attempt_attests || coalesce(selected.attests, '{}')) named(task)
--           where (named.task = any(selected.attempt_attests)) <> (named.task = any(coalesce(selected.attests, '{}')))
--             and named.task <> selected.task
--             and exists (
--               select 1 from plan_steps s where s.issue = selected.issue and s.generation = selected.generation
--                 and s.task = named.task and s.type = 'implementation'
--             )
--         )
--     ) then
--       raise exception 'finish or cancel attempts whose attestation targets change on rollback';
--     end if;
--   end if;
--   if exists (select 1 from information_schema.columns where table_schema = current_schema()
--       and table_name = 'plan_tasks' and column_name = 'attests') then
--     if exists (
--       select 1 from plan_tasks selected
--       where array(
--           select named.task
--           from unnest(coalesce(selected.attests, '{}')) named(task)
--           where named.task <> selected.task and exists (
--             select 1 from plan_steps s
--             where s.issue = selected.issue and s.generation = selected.generation
--               and s.task = named.task and s.type = 'implementation'
--           )
--           order by named.task
--         ) <> case when exists (
--           select 1 from plan_steps s
--           where s.issue = selected.issue and s.generation = selected.generation
--             and s.task = selected.task and s.type = 'implementation'
--         ) then '{}'::text[] else array(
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
--         ) end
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
-- alter table plan_tasks
--   drop column if exists attests,
--   drop column if exists attests_from_needs,
--   drop column if exists attempt_attests,
--   drop column if exists attestation_replay_place;
-- delete from schema_version where version = 20261221101726;
-- commit;
alter table plan_tasks
  add column attests text[],
  add column attests_from_needs boolean not null default false,
  add column attempt_attests text[],
  add column attestation_replay_place integer not null default 0 check (attestation_replay_place >= 0);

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
), attests_from_needs = true
where not exists (
  select 1 from plan_steps s
  where s.issue = selected.issue and s.generation = selected.generation
    and s.task = selected.task and s.type = 'implementation'
);
