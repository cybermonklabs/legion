-- Give each outstanding technical read a work point at its handoff's original deadline.
-- The phase row has no generation column: only the current plan and this generation's runs
-- may identify its task and place. A held or lingering review keeps its original deadline.
-- The episode and point ID are allocated in the same namespaces as live workflow writes.
--
-- Way back, with every daemon sharing the database stopped. Leave both effect cursors in
-- place so point keys spent by this release cannot collide after a roll forward.
-- The earlier runner rejects unknown project-state fields, so entries retained by the
-- rollback must also lose the retry timestamp introduced with technical read points.
--
-- begin;
-- delete from outbox where kind = 'core_point' and payload->>'core' = 'workflow'
--   and payload#>>'{obligation,kind}' = 'technical_read';
-- delete from core_live_obligations where core = 'workflow' and kind = 'technical_read';
-- update core_obligation_tables t set state = jsonb_set(jsonb_set(t.state,
--   '{Table,Entries}', coalesce((select jsonb_agg(e - 'RetryPoint' order by n)
--     from jsonb_array_elements(nullif(t.state#>'{Table,Entries}', 'null'::jsonb)) with ordinality a(e,n)
--     where e#>>'{ID,Kind}' <> 'technical_read'), 'null'::jsonb)),
--   '{Table,Highest}', coalesce((select jsonb_agg(e order by n)
--     from jsonb_array_elements(nullif(t.state#>'{Table,Highest}', 'null'::jsonb)) with ordinality a(e,n)
--     where e->>'Kind' <> 'technical_read'), 'null'::jsonb))
-- where t.core = 'workflow';
-- update phases set decision = decision #- '{deferredStuck,episode}'
--   where decision->'deferredStuck' ? 'episode';
-- delete from schema_version where version = 20261222124907;
-- commit;

do $$
declare
  w record;
  v_subject text;
  v_episode bigint;
  v_point_id bigint;
  v_completed bigint;
  v_due bigint;
  v_id jsonb;
begin
  for w in
    with latest as (
      select distinct on (p.issue, p.step_task)
        p.issue, p.role, p.step_task, p.step_place, p.completed_at, p.decision, i.project, i.generation,
        coalesce(nullif(i.github_repo, ''), i.repo) as issue_repo,
        i.children_wait_owner, i.children_wait_start
      from phases p join issues i on i.key = p.issue
      where p.role = 'reviewer'
        and ((p.step_task = '' and p.step_place = 0) or exists (
          select 1 from plan_steps s where s.issue = p.issue and s.generation = i.generation
            and s.task = p.step_task and s.position = p.step_place and s.role = p.role and s.agent_key <> 'owner'
        ))
      order by p.issue, p.step_task, greatest(p.entry, coalesce((
        select max(r.entry) from step_starts r where r.issue = p.issue and r.generation = i.generation
          and r.task = p.step_task and r.place = p.step_place and r.kind = 'step' and r.role = p.role
      ), 0)) desc, p.step_place desc
    )
    select l.*, coalesce(mapped.task, l.step_task) as task,
      coalesce(mapped.position, nullif(l.step_place, 0), 4) as place
    from latest l
    left join lateral (
      -- Prefer the task of the deferred pull request. If it has no task branch, use the
      -- legacy sweep's standing task: the first running phase, or the first held task
      -- when no task runs. Select that task before excluding an existing explicit row.
      select t.task, t.position
      from plan_tasks t
      left join pull_requests pr on pr.issue = l.issue and pr.branch = t.branch
        and pr.branch <> ''
        and (l.issue_repo = '' or lower(pr.repo) = lower(l.issue_repo))
        and lower(pr.repo) = lower(l.decision#>>'{deferredStuck,repo}')
        and pr.number::text = l.decision#>>'{deferredStuck,number}'
      left join plan_steps current_step on current_step.issue = t.issue and current_step.generation = t.generation
        and current_step.task = t.task and current_step.position = t.position and t.running_kind = 'step'
      cross join lateral (select case t.running_kind
        when 'retro' then 'retro'
        when 'merge' then 'merging'
        when 'step' then case current_step.role
          when 'planner' then 'planning'
          when 'implementer' then 'implementing'
          when 'tester' then 'testing'
          when 'reviewer' then 'reviewing'
          when 'acceptance' then 'accepting'
          else 'step' end
        else 'admitted' end as phase) standing
      where l.step_task = '' and l.step_place = 0 and t.issue = l.issue and t.generation = l.generation
        and (pr.issue is not null or t.state in ('running', 'held', 'stopped') or not exists (
          select 1 from plan_tasks other where other.issue = t.issue and other.generation = t.generation and other.task <> t.task
        ))
      order by pr.issue is null, t.state <> 'running',
        coalesce(t.state = 'running' and l.children_wait_owner = t.task and l.children_wait_start = standing.phase, false),
        case when t.state = 'running' then coalesce(array_position(
          array['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging']::text[],
          case when standing.phase = 'step' then 'implementing' else standing.phase end), 0) else 0 end,
        t.task
      limit 1
    ) preferred on true
    left join lateral (
      select s.task, s.position
      from plan_steps s
      where s.issue = l.issue and s.generation = l.generation and s.task = preferred.task
        and s.role = 'reviewer' and s.agent_key <> 'owner'
        and not exists (select 1 from phases own where own.issue = l.issue and own.role = l.role
          and own.step_task = s.task and own.step_place = s.position)
      order by abs(s.position - preferred.position), s.position
      limit 1
    ) mapped on true
    where l.completed_at is not null and jsonb_typeof(l.decision->'deferredStuck') = 'object'
      and coalesce(l.decision#>>'{deferredStuck,episode}', '0') = '0'
      and (l.step_task <> '' or mapped.task is not null or not exists (
        select 1 from plan_tasks t where t.issue = l.issue and t.generation = l.generation
      ))
    order by l.issue, l.step_task, l.step_place
  loop
    v_subject := format('%s/%s/%s/technical-read', w.issue, w.task, w.place);
    v_completed := floor(extract(epoch from w.completed_at) * 1000)::bigint;
    v_due := v_completed + 1800000;

    insert into core_subjects (core, subject, now, minted) values ('workflow', w.issue, 0, 0)
      on conflict (core, subject) do nothing;
    update core_subjects set minted = minted + 1 where core = 'workflow' and subject = w.issue
      returning minted into v_episode;

    insert into core_obligation_tables (core, project, state)
      select 'workflow', w.project, jsonb_build_object('Table', jsonb_build_object('LastEffect',
        coalesce(max(substr(key, length('point:' || w.project || ':') + 1)::bigint), 0)))
      from core_events where core = 'workflow' and left(key, length('point:' || w.project || ':')) = 'point:' || w.project || ':'
        and substr(key, length('point:' || w.project || ':') + 1) ~ '^[0-9]+$'
      on conflict (core, project) do nothing;

    v_id := jsonb_build_object('Kind', 'technical_read', 'Subject', v_subject, 'Episode', v_episode);
    update core_obligation_tables t set state = jsonb_set(jsonb_set(jsonb_set(t.state,
      '{Table,Entries}', coalesce(nullif(t.state#>'{Table,Entries}', 'null'::jsonb), '[]'::jsonb) ||
        jsonb_build_array(jsonb_build_object('ID', v_id, 'Created', v_completed, 'WorkPoint', v_due))),
      '{Table,Highest}', coalesce(nullif(t.state#>'{Table,Highest}', 'null'::jsonb), '[]'::jsonb) || jsonb_build_array(v_id)),
      '{Table,LastEffect}', to_jsonb(coalesce((t.state#>>'{Table,LastEffect}')::bigint, 0) + 1))
      where t.core = 'workflow' and t.project = w.project
      returning (state#>>'{Table,LastEffect}')::bigint into v_point_id;

    insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
      values ('workflow', w.project, w.issue, w.generation, 'technical_read', v_subject, v_episode);
    insert into outbox (kind, issue, payload, attempts, next_at, last_error)
      values ('core_point', w.issue, jsonb_build_object('core', 'workflow', 'project', w.project, 'id', v_point_id,
        'due', v_due, 'obligation', jsonb_build_object('kind', 'technical_read', 'subject', v_subject, 'episode', v_episode),
        'point', 'work'), 0, to_timestamp(v_due / 1000.0), '');
    update phases set decision = jsonb_set(decision, '{deferredStuck,episode}', to_jsonb(v_episode))
      where issue = w.issue and role = w.role and step_task = w.step_task and step_place = w.step_place;
  end loop;
end
$$;
