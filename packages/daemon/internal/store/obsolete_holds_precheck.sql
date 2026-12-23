-- The check before the upgrade to store migration 20261223002503_obsolete_holds. It reads the
-- database of the release before and writes nothing. It answers one row for each stop of that
-- migration: the stop's message as the migration raises it (condition), how many rows of the
-- database meet it (rows), and their issues in key order (issues). The migration stops at the
-- first of these it meets; this check counts each of them, so an upgrade over a database where
-- every count is 0 does not stop at the migration. docs/rollbacks/20261223002503_obsolete_holds.md
-- says how to run it and how to clear each stop it counts. The store's migration loader reads only
-- the *.up.sql files of the migrations directory, so this file is never applied.
--
-- It reads what the migration reads, in the migration's order: the held issues and tasks it
-- releases (its obsolete_hold_issues and obsolete_hold_tasks), each task it passes over, and for
-- each member of a task the same reads in the same order. So a member counts at the first stop the
-- migration meets for it and at no later one, and a task stopped at its place counts no member.
-- One value it cannot read as the migration does: the episode the migration mints for a new
-- obligation. The migration mints in turn, so a later member of an issue gets an episode above an
-- earlier member's, and this check reads each member's episode from the counter as it stands. So it
-- can count a stop for a spent episode that the migration would mint past, and it misses none.
with hold_issues as (
  select i.key as issue, i.generation, i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated', 'children', 'plan-sinks') as held_copy,
    coalesce(i.held_from, 'admitted') as old_place,
    not exists (select 1 from issue_plans p where p.issue = i.key and p.generation = i.generation) as unplanned
  from issues i
  where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
    and (i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated', 'children', 'plan-sinks')
      or exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
        and t.state = 'held' and t.hold_reason in ('', 'escalated', 'children')))
),
unplanned_work as (
  select i.issue from hold_issues i where i.held_copy and i.unplanned
    and (i.old_place not in ('admitted','awaiting_person') or exists (
      select 1 from step_starts s where s.issue=i.issue and s.generation=i.generation and s.run='open'))
),
hold_phases (role, phase, rank) as (
  values ('planner','planning',1), ('implementer','implementing',2), ('tester','testing',3), ('reviewer','reviewing',4),
    ('architect','accepting',5), ('acceptance','accepting',5)
),
hold_tasks as (
  select t.*, i.project, i.tree, i.next_change, i.next_change_start_number, i.next_change_start_base,
    i.default_branch, i.slot_binding_tree, i.slot_binding_generation,
    coalesce(nullif(t.branch, ''), 'legion/' || i.key) as work_branch,
    coalesce(retro.retro_beside_merge, false) as beside_merge, retro.opened_at as retro_opened_at,
    case when h.held_copy then held.held_at end as held_at,
    coalesce(i.children_wait_owner=t.task and i.children_wait_start is not null,false) as kept_child_wait,
    regexp_replace(lower(i.project), '[^a-z0-9]', '', 'g') as project_token
  from hold_issues h
  join issues i on i.key = h.issue and i.generation = h.generation
  join plan_tasks t on t.issue = h.issue and t.generation = h.generation
  left join run_retros retro on retro.issue = h.issue and retro.generation = h.generation
  left join issue_holds held on held.issue = h.issue
  where t.state = 'held' and t.hold_reason in ('', 'escalated', 'children')
),
-- Each task the migration does not skip, with what it reads of the task before its members.
placed as (
  select w.*, n.steps, mg.merger,
    w.running_kind = 'step' and (w.position not between 1 and n.steps or not exists (select 1 from plan_steps s
      where (s.issue, s.generation, s.task, s.position) = (w.issue, w.generation, w.task, w.position)))
      or w.running_kind in ('retro', 'merge') and not mg.merger as no_place
  from hold_tasks w
  cross join lateral (select count(*) as steps from plan_steps s where (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task)) n
  cross join lateral (
    with sinks as (
      select t.task from plan_tasks t where t.issue = w.issue and t.generation = w.generation
        and not exists (select 1 from plan_tasks o where o.issue = t.issue and o.generation = t.generation
          and t.task = any(o.needs))
    )
    select count(*) <> 1 or coalesce(bool_or(task = w.task), false) as merger from sinks
  ) mg
  where (w.running_kind = '' or w.kept_child_wait or w.step_wait not in ('', 'agent')
    or w.step_wait = 'agent' and w.agent_wait_effect > 0) is not true
),
tasks as (
  select w.*, g.group_end,
    case when w.running_kind = 'step' then (select coalesce(p.phase, 'step')
      from plan_steps s left join hold_phases p on p.role = case when s.agent_key = 'owner' then 'architect' else s.role end
      where (s.issue, s.generation, s.task, s.position) = (w.issue, w.generation, w.task, w.position))
      else case w.running_kind when 'merge' then 'merging' else 'retro' end end as queue_phase,
    'legion-' || w.project_token || '-' || lower(w.issue) || '-' as claim_prefix,
    w.task='default' and w.steps_by_default
      and not exists (select 1 from plan_tasks other where other.issue=w.issue and other.generation=w.generation and other.task<>w.task) as takes_unnamed
  from placed w
  cross join lateral (
    select case when w.running_kind = 'step' then (select coalesce(min(s.position) - 1, w.steps)
      from plan_steps s where (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task)
        and s.position > w.position and not s.together) else w.position end as group_end
  ) g
  where w.no_place is not true
),
members as (
  select w.*, m.position as m_position, m.place as m_place, m.role as m_role, m.phase as m_phase, m.agent_key as m_agent_key,
    exists (select 1 from step_starts s
      where (s.issue,s.generation,s.task,s.kind) = (w.issue,w.generation,w.task,w.running_kind)
        and s.place between w.position and w.group_end and s.run = 'open') as has_member_run
  from tasks w
  cross join lateral (
    select s.position as position, s.position as place,
      case when s.agent_key = 'owner' then 'architect' else s.role end as role,
      coalesce(p.phase, 'step') as phase, s.agent_key
    from plan_steps s left join hold_phases p on p.role = case when s.agent_key = 'owner' then 'architect' else s.role end
    where w.running_kind = 'step' and (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task)
      and s.position between w.position and w.group_end
    union all
    select 0, w.steps + case when w.running_kind = 'merge' and not w.beside_merge then 2 else 1 end,
      case w.running_kind when 'merge' then 'merger' else 'implementer' end,
      w.queue_phase, implementation.agent_key
    from (values (1)) as synthetic(n) left join lateral (
      select s.agent_key from plan_steps s where (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task)
        and w.running_kind = 'retro' and s.type = 'implementation' order by s.position desc limit 1
    ) implementation on true
    where w.running_kind in ('merge', 'retro')
  ) m
  where (m.role = 'architect' or w.running_kind = 'step' and m.position = any(w.join_reported)) is not true
),
-- Each member with its latest run at its place and whether the migration reads that run as of the
-- visit the hold stands for (its v_has_run).
runs as (
  select m.*, r.role as r_role, r.run as r_run, r.entry as r_entry, r.claim as r_claim, r.branch as r_branch,
    r.issue is not null and m.step_wait <> 'agent'
      and not (m.running_kind in ('merge','retro') and m.hold_reason='children' and r.run='ended') as has_run
  from members m
  left join lateral (select * from step_starts s where (s.issue,s.generation,s.task,s.kind,s.place) =
    (m.issue,m.generation,m.task,m.running_kind,m.m_position) order by s.starts desc limit 1) r on true
),
-- What the migration reads of a member whose run it keeps: its claim, the queued start it keeps and
-- the pending delivery of that start, as its v_claim_state, v_start and v_pending.
kept as (
  select r.*, c.state as claim_state, c.given, c.delivered_rows, c.released, c.same_tree,
    st.id as start_id, st.payload as start_payload, pd.claim_token as pending_claim, pd.confirmed_at as pending_confirmed_at,
    format('%s/%s/%s/%s/%s', r.issue,r.task,r.m_place,r.m_role,r.r_entry) as step_subject,
    exists (select 1 from core_live_obligations l join core_effects e
      on e.core = l.core and e.subject = l.issue and e.id = l.episode
      where l.core='workflow' and l.project=r.project and l.issue=r.issue and l.generation=r.generation and l.kind='step'
        and e.effect->'Workflow'->'Owe' @> jsonb_build_object('Task',r.task,'Place',r.m_place,'Role',r.m_role)
        and (e.effect->'Workflow'->'Owe'->>'Entry')::bigint > r.r_entry) as superseded
  from runs r
  left join lateral (
    select c.state, case when c.role = r.m_role then c.given_entry else coalesce((c.role_entries->r.m_role->>'given')::bigint,0) end as given,
      c.delivered_rows, c.state = 'suspended' and c.suspended_by = 'released' as released, c.tree = r.tree as same_tree
    from claims c where c.token = r.r_claim
  ) c on r.has_run
  left join lateral (
    select o.id, o.payload from outbox o where o.issue=r.issue and o.kind='supervise'
      and o.payload @> jsonb_build_object('op','start','tree',r.tree,'role',r.m_role,'generation',r.generation,'entry',r.r_entry,'phase',r.queue_phase)
      and coalesce(nullif(o.payload->>'claim',''),r.claim_prefix || r.m_role) = r.r_claim
      and coalesce(nullif(o.payload->>'branch',''),'legion/' || r.issue) = r.work_branch
      and (o.payload->>'planTask'=r.task or coalesce(o.payload->>'planTask','')='' and r.takes_unnamed)
      and nullif(o.payload->>'task','') is not null
      order by (o.id=any(coalesce(c.delivered_rows,'{}'::bigint[]))),o.id limit 1
  ) st on r.has_run
  left join lateral (
    select p.claim_token, p.confirmed_at from pending_task_deliveries p where p.claim_token=r.r_claim and p.generation=r.generation
      and p.entry=r.r_entry and p.phase=r.queue_phase and (p.role=r.m_role or p.role='' and exists (
        select 1 from claims c where c.token=r.r_claim and c.role=r.m_role))
      and not p.news_only
      and coalesce(nullif(p.branch,''),'legion/' || r.issue)=r.work_branch
      and (p.plan_task=r.task or p.plan_task='' and r.takes_unnamed)
    limit 1
  ) pd on r.has_run
),
queued as (
  select k.*,
    k.start_id = any(coalesce(k.delivered_rows,'{}'::bigint[])) as queue_delivered,
    k.start_id is not null and not (k.start_id = any(coalesce(k.delivered_rows,'{}'::bigint[])))
      and not coalesce((k.start_payload->>'resumeTask')::boolean,false)
      and (k.claim_state is distinct from 'failed' or not coalesce((k.start_payload->>'ruleResume')::boolean,false))
      and (coalesce(k.given,0) < k.r_entry or coalesce((k.start_payload->>'resendEntry')::boolean,false)) as keep_queue,
    coalesce(k.released,false) and not (k.given > k.r_entry or k.same_tree and k.given = k.r_entry) as released_owed,
    k.running_kind not in ('step','retro') or (k.step_wait = '' and k.start_task = '' and k.start_reason = ''
      and k.start_report = '' and k.step_wait_from = '' and not k.start_first and not k.start_pull_known) as no_start_saved
  from kept k
),
-- The member's path through the migration's loop up to the obligation it owes: the first stop it
-- meets, 'released' where a step of the loop passes over it, and 'owes' where it goes on to an
-- obligation of kind (step for a kept run, start for a wait for its agent) and subject.
paths as (
  select q.*,
    case
      when (q.has_run and q.r_role <> q.m_role) is true then 'obsolete hold run does not match the current member'
      when (q.running_kind = 'step' and q.m_position > q.position and q.has_run and q.r_run = 'open') is true
        then 'obsolete hold strands a joined member past its lead'
      when ((q.has_run or q.running_kind='step') and q.step_wait <> 'agent' and exists (
        select 1 from phases p where (p.issue,p.step_task,p.step_place,p.role) = (q.issue,q.task,q.m_position,q.m_role)
          and p.completed_at > '0001-01-01 00:00:00+00')) is true then 'released'
      when (q.running_kind = 'retro' and q.retro_opened_at is not null) is true then 'released'
      when (q.running_kind = 'retro' and q.beside_merge) is true then 'obsolete hold names a retro beside its merge at a serial place'
      when (q.has_run and q.r_run = 'ended') is true then 'released'
      when (q.has_run and (q.r_run <> 'open' or q.r_entry <= 0)) is true then 'obsolete hold has no numbered current entry'
      when q.has_run and (q.generation <= 0 or not starts_with(q.r_claim, q.claim_prefix) or length(q.r_claim) = length(q.claim_prefix)) is true
        then 'obsolete hold has invalid current entry identity'
      when q.has_run and (q.r_branch is distinct from q.work_branch) is true then 'obsolete hold run has another branch'
      when q.has_run and q.superseded is true then 'released'
      when q.has_run and (q.group_end > q.position and coalesce(q.claim_state,'') <> 'failed' and not q.released_owed and not q.keep_queue) is true
        then 'released'
      when q.has_run then 'owes'
      when (q.group_end > q.position and (q.has_member_run or q.m_position <> q.position)) is true then 'released'
      when q.no_start_saved is true and (q.running_kind = 'step' and exists (
        select 1 from phases p where (p.issue,p.step_task,p.step_place,p.role) = (q.issue,q.task,q.m_position,q.m_role)
          and p.entry > 0)) is true then 'released'
      when q.no_start_saved is true and (q.running_kind <> 'step' and q.step_wait = 'agent') is true
        then 'obsolete hold before a worker entry has no saved wait inputs'
      else 'owes'
    end as path,
    case when q.has_run then 'step' else 'start' end as kind,
    case when q.has_run then q.step_subject else format('%s/%s/%s/%s/agent-wait',q.issue,q.task,q.m_place,q.m_role) end as subject
  from queued q
),
-- The obligation of each member that owes one, as the migration finds it: its project table's
-- entries of the kind and subject (v_count, v_open) and the live projections of them.
owed as (
  select p.*, e.entries, e.open, t.state as table_state,
    (select count(*) from core_live_obligations l where l.core='workflow' and l.project=p.project
      and l.kind=p.kind and l.subject=p.subject) as live,
    coalesce((p.start_payload->>'owedEffect')::bigint,0) as start_episode
  from paths p
  left join core_obligation_tables t on t.core='workflow' and t.project=p.project
  cross join lateral (
    select count(*) as entries, min((e->'ID'->>'Episode')::bigint) as open
    from jsonb_array_elements(coalesce(nullif(t.state->'Table'->'Entries','null'::jsonb),'[]'::jsonb)) e
    where e->'ID'->>'Kind'=p.kind and e->'ID'->>'Subject'=p.subject
  ) e
  where p.path = 'owes'
),
obligations as (
  select o.issue,
    case
      when (o.entries > 1 or o.live <> o.entries) is true then 'inconsistent obsolete hold obligation'
      when (o.open is not null and not exists (select 1 from core_live_obligations l where l.core='workflow' and l.project=o.project
        and l.issue=o.issue and l.generation=o.generation and l.kind=o.kind and l.subject=o.subject and l.episode=o.open)) is true
        then 'obsolete hold obligation has no matching live projection'
      when (o.kind='step' and o.open is not null and (not exists (select 1 from core_effects e
        where e.core='workflow' and e.subject=o.issue and e.id=o.open and e.kind in ('owe_entry','owe_task')
          and e.effect @> jsonb_build_object('Part','workflow','Issue',o.issue,'Workflow',jsonb_build_object('ID',o.open,'Kind',e.kind,
            'Owe',jsonb_build_object('Claim',o.r_claim,'Task',o.task,'Place',o.m_place,'Role',o.m_role,'Entry',o.r_entry))))
        or exists (select 1 from core_events e where e.core='workflow' and e.subject=o.issue and e.key='delivered:' || o.open))) is true
        then 'obsolete hold obligation has no matching undelivered detail'
      when (o.kind='step' and o.keep_queue and o.open is null and o.start_episode=0) is true then 'released'
      when (o.kind='step' and o.open is not null and (o.keep_queue or o.queue_delivered and o.pending_claim is not null
        and (o.pending_confirmed_at is null or o.claim_state='working')) and o.start_payload @> jsonb_build_object(
        'owedEffect',o.open,'obligationGeneration',o.generation,'obligation',jsonb_build_object('kind',o.kind,'subject',o.subject,'episode',o.open)))
        is true then 'released'
      when (o.kind='step' and o.start_id is not null and o.start_episode<>0 and not coalesce(o.start_payload @> jsonb_build_object(
        'owedEffect',o.open,'obligationGeneration',o.generation,'obligation',jsonb_build_object('kind',o.kind,'subject',o.subject,'episode',o.open)),false)
        and not (o.queue_delivered and exists (select 1 from core_events e where e.core='workflow'
          and e.subject=o.issue and e.key='delivered:' || o.start_episode))) is true
        then 'obsolete hold start names another episode'
      when o.open is null and exists (
        select 1 from jsonb_array_elements(coalesce(nullif(o.table_state->'Table'->'Highest','null'::jsonb),'[]'::jsonb)) h
        where h->>'Kind'=o.kind and h->>'Subject'=o.subject
          and (h->>'Episode')::bigint >= coalesce((select s.minted from core_subjects s where s.core='workflow' and s.subject=o.issue),0)+1)
        then 'obsolete hold would reuse a spent obligation episode'
      else 'released'
    end as stop
  from owed o
),
-- A plan of two or more tasks at its issue's generation with no needs among them, of an issue that
-- has not merged, unless one of its tasks stands at its merge and every other is done or left: the
-- migration's stop after its loop.
unrecorded_needs as (
  select i.key as issue
  from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
  where i.issue_state not in ('done', 'verifying') and i.status <> 'done'
    and case when i.phase = 'held' then coalesce(i.held_from, '') else i.phase end not in ('done', 'verifying')
  group by i.key, i.generation
  having count(*) >= 2 and bool_and(t.needs = '{}')
    and not (count(*) filter (where t.running_kind = 'merge') = 1
      and bool_and(t.running_kind = 'merge' or t.state in ('done', 'left')))
),
stops as (
  select 'obsolete hold has work but no current plan' as stop, issue from unplanned_work
  union all
  select 'obsolete hold has no current line place', issue from placed where no_place is true
  union all
  select path, issue from paths where path not in ('released', 'owes')
  union all
  select stop, issue from obligations where stop <> 'released'
  union all
  select 'plan of two or more tasks records no needs', issue from unrecorded_needs
)
select c.condition, count(s.issue) as rows, coalesce(array_agg(distinct s.issue order by s.issue) filter (where s.issue is not null), '{}') as issues
from (values
  (1, 'obsolete hold has work but no current plan'),
  (2, 'obsolete hold has no current line place'),
  (3, 'obsolete hold run does not match the current member'),
  (4, 'obsolete hold strands a joined member past its lead'),
  (5, 'obsolete hold names a retro beside its merge at a serial place'),
  (6, 'obsolete hold has no numbered current entry'),
  (7, 'obsolete hold has invalid current entry identity'),
  (8, 'obsolete hold run has another branch'),
  (9, 'obsolete hold before a worker entry has no saved wait inputs'),
  (10, 'inconsistent obsolete hold obligation'),
  (11, 'obsolete hold obligation has no matching live projection'),
  (12, 'obsolete hold obligation has no matching undelivered detail'),
  (13, 'obsolete hold start names another episode'),
  (14, 'obsolete hold would reuse a spent obligation episode'),
  (15, 'plan of two or more tasks records no needs')
) as c (n, condition)
left join stops s on s.stop = c.condition
group by c.n, c.condition
order by c.n;
