-- The attested join writer used input commits as both keys and values. Recover a
-- snapshot only when the archived row also holds the task's .join checkpoint.
-- The first removal migration archived implementation tasks, and the next
-- archived the remaining joins. A checkpoint must be unique across both.
-- The .join head stays in the archive. It is not the prepared pull's head.
-- If a dependency has a different joined and passed head, the writer recorded
-- the joined head alone. This migration cannot prove the full input snapshot.
--
-- The way back keeps the recovered snapshots, as the branch-keyed migration does.
--
-- delete from schema_version where version = 20261229092058;

set local lock_timeout = '500ms';

do $$
declare
  archive_table text;
  archive_query text := 'select null::text as issue, null::text as project, null::jsonb as payload where false';
  full_commit text := '^([0-9a-f]{40}|[0-9a-f]{64})$';
  candidate record;
  locked_tasks bigint;
  conversion text;
begin
  foreach archive_table in array array['daemon_task_writes_removed', 'task_branch_rows_removed'] loop
    if to_regclass(format('%I.%I', current_schema(), archive_table)) is not null then
      archive_query := archive_query || format($archive$
        union all select issue, project, payload from %I.%I
        where kind = 'task_branch' and coalesce(payload->'readAttestations', 'false'::jsonb) = 'false'::jsonb
      $archive$, current_schema(), archive_table);
    end if;
  end loop;

  conversion := format($convert$
  with archived_rows as (%s), waiting as (
    select t.issue, t.generation, t.task, t.needs, t.join_attempt, $7::text as project,
      coalesce(nullif(t.branch, ''), 'legion/' || t.issue) || '.join' as join_branch
    from plan_tasks t
    where (t.issue, t.generation, t.task, t.needs, t.join_attempt) = ($2, $3, $4, $5, $6)
      and t.branch is not distinct from $8::text
      and t.state = 'running' and t.running_kind = 'step' and t.step_wait = 'join' and t.join_attempt > 0
      and t.legacy_join_evidence in ('missing', 'contradictory') and t.joined_inputs = '{}'::jsonb and t.joined_head = ''
      and cardinality(t.needs) > 1
      and exists (
        select 1 from run_retros r where r.issue = t.issue and r.generation = t.generation and r.task_attestations
        for share
      )
  ), exact_archive as (
    select w.issue, w.generation, w.task, jsonb_agg(a.payload->'heads')->0 as heads
    from waiting w
    join archived_rows a on a.issue = w.issue and a.project = w.project
      and a.payload->'task' = to_jsonb(w.task)
      and jsonb_typeof(a.payload->'generation') = 'number' and a.payload->>'generation' = w.generation::text
      and jsonb_typeof(a.payload->'attempt') = 'number' and a.payload->>'attempt' = w.join_attempt::text
    group by w.issue, w.generation, w.task
    having count(*) = 1
  ), recovered as (
    select w.issue, w.generation, w.task, w.join_attempt, dep.inputs
    from waiting w
    join exact_archive a using (issue, generation, task)
    cross join lateral (
      select jsonb_object_agg(d.task, d.passed_head) as inputs,
        jsonb_object_agg(d.passed_head, d.passed_head) as heads
      from unnest(w.needs) n(task)
      join plan_tasks d on d.issue = w.issue and d.generation = w.generation and d.task = n.task
      where d.state in ('done', 'passed') and not d.ended_unmerged
        and d.joined_head in ('', d.passed_head)
        and d.passed_head collate "C" ~ $1 and d.passed_head !~ '^0+$'
        and (cardinality(d.needs) = 0 or exists (
          select 1 from retained_roles s
          where (s.issue, s.generation, s.task) = (d.issue, d.generation, d.task) and s.type = 'implementation'
          for share
        ))
      having count(*) = cardinality(w.needs)
        and count(distinct d.task) = count(*) and count(distinct d.passed_head) = count(*)
    ) dep
    where jsonb_typeof(a.heads->w.join_branch) = 'string'
      and (a.heads->>w.join_branch) collate "C" ~ $1 and (a.heads->>w.join_branch) !~ '^0+$'
      and a.heads = dep.heads || jsonb_build_object(w.join_branch, a.heads->w.join_branch)
  )
  update plan_tasks t set legacy_join_evidence = 'archived', joined_inputs = r.inputs
  from recovered r
  where (t.issue, t.generation, t.task, t.join_attempt) = (r.issue, r.generation, r.task, r.join_attempt)
    and t.state = 'running' and t.running_kind = 'step' and t.step_wait = 'join'
    and t.legacy_join_evidence in ('missing', 'contradictory') and t.joined_inputs = '{}'::jsonb and t.joined_head = ''
  $convert$, archive_query);

  for candidate in execute format($candidates$
    with archived_rows as (%s), unique_archives as (
      select issue, project, payload->'task' as task, payload->>'generation' as generation, payload->>'attempt' as attempt
      from archived_rows
      where jsonb_typeof(payload->'generation') = 'number' and jsonb_typeof(payload->'attempt') = 'number'
      group by 1, 2, 3, 4, 5
      having count(*) = 1
    )
    select t.issue, t.generation, t.task, t.needs, t.join_attempt, t.branch, i.project
    from plan_tasks t
    join issues i on i.key = t.issue and i.generation = t.generation
    join run_retros r on r.issue = t.issue and r.generation = t.generation and r.task_attestations
    join unique_archives a on (a.issue, a.project, a.task, a.generation, a.attempt) =
      (t.issue, i.project, to_jsonb(t.task), t.generation::text, t.join_attempt::text)
    where t.state = 'running' and t.running_kind = 'step' and t.step_wait = 'join' and t.join_attempt > 0
      and t.legacy_join_evidence in ('missing', 'contradictory') and t.joined_inputs = '{}'::jsonb and t.joined_head = ''
      and cardinality(t.needs) > 1
    order by t.issue, t.generation, t.task
  $candidates$, archive_query)
  loop
    perform 1 from issues i
    where i.key = candidate.issue and i.generation = candidate.generation and i.project = candidate.project
    for share;
    if not found then
      continue;
    end if;

    perform 1 from plan_tasks t
    where t.issue = candidate.issue and t.generation = candidate.generation
      and (t.task = candidate.task or t.task = any(candidate.needs))
    order by t.task for no key update;
    get diagnostics locked_tasks = row_count;
    if locked_tasks <> cardinality(candidate.needs) + 1 then
      continue;
    end if;

    execute conversion using full_commit, candidate.issue, candidate.generation, candidate.task, candidate.needs,
      candidate.join_attempt, candidate.project, candidate.branch;
  end loop;
end $$;
