-- Follow docs/kubernetes/the-ways-back-a-rollback-runs.md to project accepted task
-- receipts before starting the earlier release.
--
-- It carries no way back. Keep the staged work and receipts because Dispatch may
-- have committed an import or report before the local daemon received its reply.

alter table pending_task_deliveries add column task_launch jsonb;

create table task_workflow_imports (
  issue text primary key,
  project text not null,
  import_id uuid not null unique,
  generation bigint not null,
  tasks jsonb not null check (jsonb_typeof(tasks) = 'array'),
  legacy jsonb not null check (jsonb_typeof(legacy) = 'object'),
  payload jsonb,
  receipt jsonb,
  imported_at timestamptz
);

create index task_workflow_imports_owed on task_workflow_imports (project, issue) where imported_at is null;
create trigger task_workflow_imports_tree_fence after insert or update or delete on task_workflow_imports
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger task_workflow_imports_truncate_fence before truncate on task_workflow_imports
  for each statement execute function legion_tree_fence();

create table task_workflow_import_reports (
  issue text not null references task_workflow_imports(issue) on delete cascade,
  attempt uuid not null,
  launch bigint not null check (launch > 0),
  session text not null check (session <> ''),
  facts jsonb not null,
  receipt jsonb,
  primary key (issue, attempt, launch)
);

create index task_workflow_import_reports_owed
  on task_workflow_import_reports (issue) where receipt is null;
create trigger task_workflow_import_reports_tree_fence after insert or update or delete on task_workflow_import_reports
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger task_workflow_import_reports_truncate_fence before truncate on task_workflow_import_reports
  for each statement execute function legion_tree_fence();

with active as (
  select i.*
  from issues i
  where i.phase <> 'done'
    or exists (select 1 from step_starts r where r.issue = i.key and r.run = 'open')
    or exists (select 1 from plan_tasks t where t.issue = i.key
      and (t.generation = 0 and t.state in ('waiting', 'running', 'held', 'stopped')
        or t.generation = i.generation and t.state = 'stopped'))
), roles as (
  select t.issue, t.generation, t.task, t.block_id, t.needs, t.block_text, t.merges,
    coalesce((to_jsonb(t)->>'does_not_merge')::boolean, false) as does_not_merge,
    t.state, t.position as legacy_cursor,
    s.position, s.role, s.type, s.agent_key,
    sum(case when s.together then 0 else 1 end) over (
      partition by t.issue, t.generation, t.task order by s.position
    ) as step_group,
    first_value(s.position) over (
      partition by t.issue, t.generation, t.task order by (s.type = 'implementation') desc, s.position
    ) as identity_position
  from active i
  join plan_tasks t on t.issue = i.key and t.generation in (0, i.generation)
  join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task
), named as (
  select r.*,
    case when r.position = r.identity_position then r.task
      else 'converted-' || md5(jsonb_build_array(r.issue, r.generation, r.task, r.position)::text)
    end as id,
    max(r.step_group) over (partition by r.issue, r.generation, r.task) as last_group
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
    'needs', dependencies.ids,
    'attests', attestation.ids,
    'stopped', n.state = 'stopped' and n.position >= n.legacy_cursor,
    'merges', not n.does_not_merge and n.position = n.identity_position and
      (n.merges or n.type = 'implementation' and not exists (
        select 1 from plan_tasks downstream where (downstream.issue, downstream.generation) = (n.issue, n.generation)
          and n.task = any(downstream.needs)))
  )) order by n.generation, n.task, n.position) as tasks
  from named n
  cross join lateral (
    select coalesce(jsonb_agg(input.id order by input.task, input.position), '[]') as ids
    from named input
    where input.issue = n.issue and input.generation = n.generation
      and ((input.task = n.task and input.step_group = n.step_group - 1)
        or (n.step_group = 1 and input.task = any(n.needs) and input.step_group = input.last_group))
  ) dependencies
  cross join lateral (
    select coalesce(jsonb_agg(input.id order by input.task, input.position), '[]') as ids
    from named input
    where n.type in ('testing', 'review') and input.type = 'implementation'
      and input.issue = n.issue and input.generation = n.generation
      and ((input.task = n.task and input.step_group < n.step_group)
        or (input.task = any(n.needs) and not exists (
          select 1 from named own where own.issue = n.issue and own.generation = n.generation
            and own.task = n.task and own.type = 'implementation'
        )))
  ) attestation
  group by n.issue
)
insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
select i.key, i.project, md5(jsonb_build_array('task-workflow-import', i.project, i.key, i.generation)::text)::uuid,
  i.generation, coalesce(graph.tasks, '[]'), jsonb_build_object(
  'issue', to_jsonb(i),
  'plan_versions', coalesce((select jsonb_agg(to_jsonb(p) order by p.generation, p.version)
    from issue_plans p where p.issue = i.key), '[]'),
  'tasks', coalesce((select jsonb_agg(to_jsonb(t) order by t.generation, t.task)
    from plan_tasks t where t.issue = i.key), '[]'),
  'steps', coalesce((select jsonb_agg(to_jsonb(s) order by s.generation, s.task, s.position)
    from plan_steps s where s.issue = i.key), '[]'),
  'phases', coalesce((select jsonb_agg(to_jsonb(p) order by to_jsonb(p)::text)
    from phases p where p.issue = i.key), '[]'),
  'pull_requests', coalesce((select jsonb_agg(to_jsonb(p) order by p.repo, p.number)
    from pull_requests p where p.issue = i.key), '[]'),
  'experiments', coalesce((select jsonb_agg(to_jsonb(e) order by e.experiment)
    from experiment_assignments e where e.issue_key = i.key), '[]'),
  'person_wait', (select jsonb_build_object('ask_id', a.ask, 'ask_revision', a.seq)
    from root_asks a where a.issue = i.key and a.ask = i.awaiting_ask and a.seq > 0
      and i.awaiting_answered_at is null),
  'runs', coalesce((select jsonb_agg(to_jsonb(r) order by r.generation, r.task, r.kind, r.place, r.starts)
    from step_starts r where r.issue = i.key), '[]'),
  'attestations', coalesce((select jsonb_agg(to_jsonb(a) order by to_jsonb(a)::text)
    from task_attestations a where a.issue = i.key), '[]'),
  'live_obligations', coalesce((select jsonb_agg(to_jsonb(o) order by o.kind, o.subject, o.episode)
    from core_live_obligations o where o.project = i.project and o.issue = i.key), '[]'),
  'claims', coalesce((select jsonb_agg(jsonb_build_object('token', c.token, 'session', c.session,
      'generation', c.generation, 'state', c.state, 'locator', c.locator, 'role', c.role,
      'serving_generation', c.serving_generation, 'served_entry', c.served_entry, 'role_entries', c.role_entries,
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
