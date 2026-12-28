-- Recover the input snapshot of a legacy join from its archived task_branch row.
-- A multi-input writer can also checkpoint the task's own .join branch. That head
-- is neither a dependency nor the head of the prepared pull request.
-- The outcome records whether this migration recovered the inputs or found evidence
-- that cannot be used. The only stored input snapshot stays in joined_inputs.
-- The workflow checks the completeness of any existing snapshot. Its input rules
-- can exclude a dependency that had to be delivered separately.
--
-- Run the way back with the daemon stopped. Keep the recovered snapshots as well as
-- any newer snapshots that the daemon has written since conversion.
--
-- begin;
-- alter table if exists plan_tasks drop column if exists legacy_join_evidence;
-- delete from schema_version where version = 20261226130439;
-- commit;

alter table plan_tasks add column legacy_join_evidence text not null default ''
  check (legacy_join_evidence in ('', 'archived', 'missing', 'ambiguous', 'contradictory'));

do $$
declare
  archive_query text := 'select null::text as issue, null::text as project, null::jsonb as payload where false';
  full_commit text := '^([0-9a-f]{40}|[0-9a-f]{64})$';
begin
  if to_regclass(format('%I.task_branch_rows_removed', current_schema())) is not null then
    archive_query := format($archive$
      select issue, project, payload from %I.task_branch_rows_removed
      where kind = 'task_branch' and coalesce(payload->'readAttestations', 'false'::jsonb) = 'false'::jsonb
    $archive$, current_schema());
  end if;

  execute format($convert$
    with archived_rows as (%s),
    waiting as (
      select t.issue, t.generation, t.task, t.needs, t.join_attempt, t.joined_inputs, i.project,
        coalesce(nullif(t.branch, ''), 'legion/' || t.issue) || '.join' as join_branch
      from plan_tasks t
      join issues i on i.key = t.issue and i.generation = t.generation
      where t.state = 'running' and t.step_wait = 'join'
    ),
    exact_archive as (
      select w.issue, w.generation, w.task, count(*) as candidates, (jsonb_agg(a.payload)->0)->'heads' as heads
      from waiting w
      join archived_rows a on a.issue = w.issue and a.project = w.project
        and a.payload->'task' = to_jsonb(w.task)
        and jsonb_typeof(a.payload->'generation') = 'number' and a.payload->>'generation' = w.generation::text
        and jsonb_typeof(a.payload->'attempt') = 'number' and a.payload->>'attempt' = w.join_attempt::text
      where w.join_attempt > 0
      group by w.issue, w.generation, w.task
    ),
    classified as (
      select w.issue, w.generation, w.task, dep.inputs,
        case
          when a.candidates > 1 then 'ambiguous'
          when w.join_attempt < 1 or cardinality(w.needs) = 0 then 'missing'
          when exists (
            select 1 from jsonb_each(w.joined_inputs) as entry(key, value)
            where jsonb_typeof(entry.value) <> 'string' or (entry.value #>> '{}') collate "C" !~ $1
              or (entry.value #>> '{}') ~ '^0+$'
          ) then 'contradictory'
          when a.heads is null then case when w.joined_inputs = '{}'::jsonb then 'missing' else '' end
          when jsonb_typeof(a.heads) <> 'object' then 'contradictory'
          when dep.branch_collision or cardinality(w.needs) > 1 and w.join_branch = any(dep.branches) then 'ambiguous'
          when exists (
            select 1 from jsonb_each(case when jsonb_typeof(a.heads) = 'object' then a.heads else '{}'::jsonb end) as entry(key, value)
            where jsonb_typeof(entry.value) <> 'string' or (entry.value #>> '{}') collate "C" !~ $1
              or (entry.value #>> '{}') ~ '^0+$'
              or (dep.complete and entry.key <> all(dep.branches)
                  and (cardinality(w.needs) < 2 or entry.key <> w.join_branch))
          ) or exists (
            select 1 from jsonb_each(dep.inputs) as entry(key, value)
            where w.joined_inputs ? entry.key and w.joined_inputs->entry.key is distinct from entry.value
          ) then 'contradictory'
          when not dep.complete or not (dep.inputs ?& w.needs) then 'missing'
          when w.joined_inputs = '{}'::jsonb then 'archived'
          else ''
        end as outcome
      from waiting w
      left join exact_archive a using (issue, generation, task)
      cross join lateral (
        select count(branch) = cardinality(w.needs) as complete,
          count(distinct branch) <> count(branch) as branch_collision,
          coalesce(array_agg(branch) filter (where branch is not null), '{}'::text[]) as branches,
          coalesce(jsonb_object_agg(task, a.heads->branch) filter (where a.heads ? branch), '{}'::jsonb) as inputs
        from (
          select n.task, case when t.task is not null then coalesce(nullif(t.branch, ''), 'legion/' || w.issue) end as branch
          from unnest(w.needs) as n(task)
          left join plan_tasks t on t.issue = w.issue and t.generation = w.generation and t.task = n.task
        ) as mapped
      ) as dep
    )
    update plan_tasks t set legacy_join_evidence = c.outcome,
      joined_inputs = case when c.outcome = 'archived' then c.inputs else t.joined_inputs end
    from classified c
    where c.outcome <> '' and (t.issue, t.generation, t.task) = (c.issue, c.generation, c.task)
  $convert$, archive_query) using full_commit;
end $$;
