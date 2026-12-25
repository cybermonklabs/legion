-- 20261224031757_task_workflow_imports.up.sql prepares each issue's conversion before the earlier
-- preparation migration can refuse a check-only plan or discard queued preparation. The import ID
-- survives a lost Dispatch reply. The daemon sends the inventory only after it takes the leader epoch.
--
-- begin;
-- alter table pending_task_deliveries drop column task_launch;
-- drop table task_workflow_imports;
-- delete from schema_version where version = 20261224031757;
-- commit;

alter table pending_task_deliveries add column task_launch jsonb;

create table task_workflow_imports (
  issue text primary key,
  project text not null,
  import_id uuid not null unique default gen_random_uuid(),
  generation bigint not null,
  tasks jsonb not null check (jsonb_typeof(tasks) = 'array'),
  legacy jsonb not null check (jsonb_typeof(legacy) = 'object'),
  imported_at timestamptz
);

create index task_workflow_imports_owed on task_workflow_imports (project, issue) where imported_at is null;

with active as (
  select i.key, i.project, i.generation, i.title, i.status, i.phase, i.last_dispatch_seq
  from issues i
  where i.phase <> 'done'
    or exists (select 1 from step_starts r where r.issue = i.key and r.run = 'open')
    or exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = 0
      and t.state in ('waiting', 'running', 'held', 'stopped'))
), roles as (
  select t.issue, t.generation, t.task, t.block_id, t.needs, t.block_text, t.part_of, t.merges,
    s.position, s.role, s.type, s.agent_key,
    first_value(s.position) over (
      partition by t.issue, t.generation, t.task order by (s.type = 'implementation') desc, s.position
    ) as identity_position,
    lag(s.position) over (partition by t.issue, t.generation, t.task order by s.position) as previous_position
  from active i
  join plan_tasks t on t.issue = i.key and t.generation in (0, i.generation)
  join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task
), named as (
  select r.*,
    case when r.position = r.identity_position then r.task
      else 'converted-' || md5(jsonb_build_array(r.issue, r.generation, r.task, r.position)::text)
    end as id
  from roles r
), graph as (
  select n.issue, jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
    'id', n.id,
    'block_id', case when n.position = n.identity_position then nullif(n.block_id, '') end,
    'legacy_task', n.task,
    'legacy_place', n.position,
    'generation', n.generation,
    'role', n.role,
    'type', n.type,
    'agent', nullif(n.agent_key, ''),
    'body', n.block_text,
    'needs', case when n.previous_position is not null then to_jsonb(array[previous.id]) else upstream.ids end,
    'merges', n.merges and n.position = n.identity_position
  )) order by n.generation, n.task, n.position) as tasks
  from named n
  left join named previous on previous.issue = n.issue and previous.generation = n.generation
    and previous.task = n.task and previous.position = n.previous_position
  left join lateral (
    select coalesce(jsonb_agg(dependency.id order by dependency.task), '[]') as ids
    from (
      select distinct on (input.task) input.id, input.task
      from named input
      where input.issue = n.issue and input.generation = n.generation and input.task = any(n.needs)
      order by input.task, input.position desc
    ) dependency
  ) upstream on true
  group by n.issue
)
insert into task_workflow_imports (issue, project, generation, tasks, legacy)
select i.key, i.project, i.generation, coalesce(graph.tasks, '[]'), jsonb_build_object(
  'issue', to_jsonb(i),
  'plan_versions', coalesce((select jsonb_agg(to_jsonb(p) order by p.generation, p.version)
    from issue_plans p where p.issue = i.key), '[]'),
  'tasks', coalesce((select jsonb_agg(to_jsonb(t) order by t.generation, t.task)
    from plan_tasks t where t.issue = i.key), '[]'),
  'runs', coalesce((select jsonb_agg(to_jsonb(r) order by r.generation, r.task, r.kind, r.place, r.starts)
    from step_starts r where r.issue = i.key), '[]'),
  'attestations', coalesce((select jsonb_agg(to_jsonb(a) order by to_jsonb(a)::text)
    from task_attestations a where a.issue = i.key), '[]'),
  'live_obligations', coalesce((select jsonb_agg(to_jsonb(o) order by o.kind, o.subject, o.episode)
    from core_live_obligations o where o.project = i.project and o.issue = i.key), '[]'),
  'claims', coalesce((select jsonb_agg(jsonb_build_object('token', c.token, 'session', c.session,
      'generation', c.generation, 'state', c.state, 'locator', c.locator,
      'ended_at', c.process_ended_at, 'ended_generation', c.process_ended_generation) order by c.token)
    from claims c where c.issue = i.key), '[]'),
  'deliveries', coalesce((select jsonb_agg(to_jsonb(d) order by d.claim_token)
    from pending_task_deliveries d join claims c on c.token = d.claim_token where c.issue = i.key), '[]'),
  'outbox', coalesce((select jsonb_agg(to_jsonb(o) order by o.id)
    from outbox o where o.issue = i.key and o.kind in (
      'supervise', 'task_branch', 'task_attestation_read', 'wait_due', 'core_point', 'notice', 'owner_step_notice',
      'agent_message', 'step_record', 'plan_record', 'dispatch_status'
    )), '[]')
)
from active i left join graph on graph.issue = i.key;
