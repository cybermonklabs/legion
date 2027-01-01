with held as (
  select t.*, i.tree, i.default_branch, i.next_change, i.next_change_start_number, i.next_change_start_base,
    i.slot_binding_tree = i.tree and i.slot_binding_generation = i.generation as slot_bound,
    coalesce(nullif(t.branch, ''), 'legion/' || i.key) as work_branch,
    'legion-' || regexp_replace(lower(i.project), '[^a-z0-9]', '', 'g') || '-' || lower(i.key) || '-' as claim_prefix,
    t.task = 'default' and t.steps_by_default and not exists (select from plan_tasks o
      where o.issue = t.issue and o.generation = t.generation and o.task <> t.task) as takes_unnamed,
    coalesce(retro.retro_beside_merge, false) as beside_merge,
    (select count(*) from plan_steps s where (s.issue, s.generation, s.task) = (t.issue, t.generation, t.task)) as steps
  from issues i
  join plan_tasks t on t.issue = i.key and t.generation = i.generation
  left join run_retros retro on retro.issue = i.key and retro.generation = i.generation
  where t.state = 'held' and t.hold_reason in ('', 'escalated', 'children') and t.step_wait = ''
),
role_phases (role, phase) as (
  values ('planner', 'planning'), ('implementer', 'implementing'), ('tester', 'testing'), ('reviewer', 'reviewing'), ('acceptance', 'accepting')
),
places as (
  select h.*, s.position as run_place, s.position as subject_place, s.role as owes, coalesce(p.phase, 'step') as queue_phase,
    case when s.agent_key <> '' then 'key:' || s.agent_key else format('step:%s:%s', s.position, h.task) end as step_agent
  from held h
  join plan_steps s on (s.issue, s.generation, s.task, s.position) = (h.issue, h.generation, h.task, h.position)
  left join role_phases p on p.role = s.role
  where h.running_kind = 'step' and s.agent_key <> 'owner'
  union all
  select h.*, 0, h.steps + case when h.running_kind = 'merge' and not h.beside_merge then 2 else 1 end,
    case h.running_kind when 'merge' then 'merger' else 'implementer' end, case h.running_kind when 'merge' then 'merging' else 'retro' end,
    case when h.running_kind = 'retro' then (select case s.agent_key when 'owner' then null when '' then format('step:%s:%s', s.position, h.task)
        else 'key:' || s.agent_key end
      from plan_steps s where (s.issue, s.generation, s.task) = (h.issue, h.generation, h.task) and s.type = 'implementation'
      order by s.position desc limit 1) end
  from held h
  where h.running_kind in ('merge', 'retro')
),
owed as (
  select p.*, r.claim, r.entry, r.entry_task, format('%s/%s/%s/%s/%s', p.issue, p.task, p.subject_place, p.owes, r.entry) as subject
  from places p
  join lateral (select * from step_starts s where (s.issue, s.generation, s.task, s.kind, s.place) =
    (p.issue, p.generation, p.task, p.running_kind, p.run_place) order by s.starts desc limit 1) r on r.run = 'open'
)
select o.issue, queued.id as stood,
  case when queued.id is not null then (queued.payload || jsonb_build_object('resendEntry', true, 'planTask', o.task)) - 'resumeTask' - 'ruleResume'
  else jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', o.tree, 'role', o.owes, 'claim', nullif(o.claim, o.claim_prefix || o.owes),
    'task', coalesce(nullif(o.entry_task, ''), unread.task), 'planTask', o.task, 'generation', o.generation, 'phase', o.queue_phase,
    'entry', o.entry, 'resendEntry', true,
    'roundNamed', nullif(case when o.entry_task <> '' then o.owes = 'reviewer' or o.queue_phase = 'step' else unread.round_named end, false),
    'agent', o.step_agent, 'branch', nullif(o.work_branch, 'legion/' || o.issue),
    'needsSlot', case when o.queue_phase not in ('accepting', 'retro', 'merging') or o.slot_bound then true end,
    'startAt', case when o.next_change = o.generation and o.work_branch = 'legion/' || o.issue and o.next_change_start_number > 0
      and coalesce(nullif(o.next_change_start_base, ''), nullif(o.default_branch, '')) is not null
      then jsonb_build_object('bookmark', o.work_branch, 'base', coalesce(nullif(o.next_change_start_base, ''), o.default_branch)) end))
  end || jsonb_build_object('owedEffect', $1::jsonb->o.subject, 'obligationGeneration', o.generation,
    'obligation', jsonb_build_object('kind', 'step', 'subject', o.subject, 'episode', $1::jsonb->o.subject)) as payload
from owed o
left join claims c on c.token = o.claim
left join lateral (
  select q.id, q.payload from outbox q where q.issue = o.issue and q.kind = 'supervise'
    and q.payload @> jsonb_build_object('op', 'start', 'tree', o.tree, 'role', o.owes, 'generation', o.generation, 'entry', o.entry, 'phase', o.queue_phase)
    and coalesce(nullif(q.payload->>'claim', ''), o.claim_prefix || o.owes) = o.claim
    and coalesce(nullif(q.payload->>'branch', ''), 'legion/' || o.issue) = o.work_branch
    and (q.payload->>'planTask' = o.task or coalesce(q.payload->>'planTask', '') = '' and o.takes_unnamed)
    and nullif(q.payload->>'task', '') is not null
  order by q.id = any(coalesce(c.delivered_rows, '{}')), q.id limit 1
) queued on true
left join lateral (
  select d.task, d.round_named from pending_task_deliveries d where d.claim_token = o.claim and d.generation = o.generation and d.entry = o.entry
    and d.phase = o.queue_phase and (d.role = o.owes or d.role = '' and c.role = o.owes) and not d.news_only
    and coalesce(nullif(d.branch, ''), 'legion/' || o.issue) = o.work_branch and (d.plan_task = o.task or d.plan_task = '' and o.takes_unnamed)
  limit 1
) unread on true
