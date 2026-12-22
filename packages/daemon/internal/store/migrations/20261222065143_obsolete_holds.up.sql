-- Release obsolete holds without moving saved entries. Keep their exact step obligations. The
-- ordinary entry repair renders work without saved text and judges a saved review round before
-- restarting its reviewer. Other entries with saved work get their ordinary start here. A step
-- entered before runs were recorded, with no start saved, keeps the entry on its phases row: the
-- boot opens its run and the ordinary entry repair sends that entry's work. A step no entry
-- reached, held with no start saved, waits for its agent with no input to carry, and starts fresh.
-- The project table and point rows use the shapes in
-- 20261218200127_legacy_agent_waits, with DeliverBound for an entered step and StartBound only for
-- an unentered agent wait. The ordinary child-input wait holds a terminal place that never entered.
-- An issue held for its plan's unrecorded needs (hold reason plan-sinks) keeps that hold, which the
-- workflow core keeps from boot on, and its copy. Each task held beneath it is released as any
-- other, and an unentered retro or merge gets the ordinary child-input wait, but no start,
-- obligation or point is written for the issue while its plan's needs stay unrecorded. The version
-- that records them ends the hold and starts each released task that stands at a step with no
-- open run (workflow's endSinksHold); a step whose run stays open under a failed claim, a joined
-- group's lead among them, is the ordinary failed claim, which `legion claims retry` starts again.
-- A released task whose step waits for its agent with no held start behind it (agent_wait_effect
-- 0) has that wait cleared, as the record ends a step's wait: the core keeps no wait it holds no
-- start for, so that version starts the step.
-- A held task at a group of steps that run together (plan_steps.together) stops the migration,
-- whatever the issue's hold, where a member past the group's lead has not reported to the join
-- (plan_tasks.join_reported), live or not: the workflow core ends a run at a place its task does
-- not stand at (core/workflow's runOver) and withdraws the obligation owed for it, and the task
-- stands at its lead's place, so this release can never complete that join. Finish the join on the
-- release before, then upgrade again.
--
-- Way back to the preceding release, with all daemons sharing this database stopped: leave the
-- ordinary starts, obligations, points, run identities and receipts in place. Do not restore holds
-- or remove a pending start the old release can deliver. Entry repair of a debt with no saved text
-- resumes on roll-forward. Re-arm only this migration, to visit new obsolete holds written meanwhile.
-- The two retired queued notices are not recreated on rollback. If the old release queues either
-- again, roll-forward retires it without changing any normal pending start or other notice.
-- This release counts a step's return to itself as a move (phase.MovePairs, phase.IsMovePair): a
-- hook prompt (outbox kind hook_prompt) can name implementing-implementing, testing-testing or
-- reviewing-reviewing. The preceding release refuses such a row at every attempt (its
-- phase.IsMovePair) and retries it until the roll-forward, so the way back deletes each one still
-- queued: a delivered prompt has left the outbox already, and with every daemon stopped a lease
-- is no delivery in flight. The prompt is advisory and its words reach nobody. Every other row
-- stays. Before the rollback, drop each such pair from every hook's `moves` in the deployment's
-- configuration, which the preceding release's loader refuses
-- (docs/rollbacks/20261222065143_obsolete_holds.md).
--
-- begin;
-- delete from outbox where kind = 'hook_prompt' and payload->>'from' = payload->>'to'
--   and payload->>'to' in ('implementing', 'testing', 'reviewing');
-- delete from schema_version where version = 20261222065143;
-- commit;

create temporary table obsolete_hold_issues on commit drop as
select i.key as issue, i.generation, i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated', 'children') as held_copy,
  coalesce(i.held_from, 'admitted') as old_place,
  not exists (select 1 from issue_plans p where p.issue = i.key and p.generation = i.generation) as unplanned,
  i.phase = 'held' and coalesce(i.hold_reason, '') = 'plan-sinks' as sinks_held
from issues i
where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
  and (i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated', 'children')
    or exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
      and t.state = 'held' and t.hold_reason in ('', 'escalated', 'children')));

-- 20261207052831_step_runs already gave historical entered work on today's line a default plan.
-- Do not guess configuration for an issue the old writer did not supply with a plan.
do $$
declare
  h record;
begin
  select * into h from obsolete_hold_issues i where i.held_copy and i.unplanned
    and (i.old_place not in ('admitted','awaiting_person') or exists (
      select 1 from step_starts s where s.issue=i.issue and s.generation=i.generation and s.run='open'))
    order by i.issue limit 1;
  if found then
    raise exception 'obsolete hold has work but no current plan: issue %, generation %, phase %',h.issue,h.generation,h.old_place;
  end if;
end $$;

create temporary table obsolete_hold_tasks on commit drop as
select t.*, i.project, i.tree, i.next_change, i.next_change_start_number, i.next_change_start_base,
  i.next_change_start_head, i.default_branch, i.slot_binding_tree, i.slot_binding_generation,
  coalesce(nullif(t.branch, ''), 'legion/' || i.key) as work_branch,
  coalesce(retro.retro_beside_merge, false) as beside_merge, retro.opened_at as retro_opened_at,
  case when h.held_copy then held.held_at end as held_at, i.moved_at, h.sinks_held,
  coalesce(i.children_wait_owner=t.task and i.children_wait_start is not null,false) as kept_child_wait,
  regexp_replace(lower(i.project), '[^a-z0-9]', '', 'g') as project_token
from obsolete_hold_issues h
join issues i on i.key = h.issue and i.generation = h.generation
join plan_tasks t on t.issue = h.issue and t.generation = h.generation
left join run_retros retro on retro.issue = h.issue and retro.generation = h.generation
left join issue_holds held on held.issue = h.issue
where t.state = 'held' and t.hold_reason in ('', 'escalated', 'children');

-- Rank by the phase of the lead place for issue/queue standing. Later members have their own
-- role, place, entry and owned work; a row in testing can owe a reviewer at a different place.
create temporary table obsolete_hold_phases (role text primary key, phase text not null, rank integer not null) on commit drop;
insert into obsolete_hold_phases values ('planner','planning',1), ('implementer','implementing',2),
  ('tester','testing',3), ('reviewer','reviewing',4), ('architect','accepting',5), ('acceptance','accepting',5);

do $$
declare
  w record;
  m record;
  r step_starts%rowtype;
  v_start outbox%rowtype;
  v_pending pending_task_deliveries%rowtype;
  v_pr pull_requests%rowtype;
  v_count integer;
  v_steps integer;
  v_group_end integer;
  v_merges boolean;
  v_has_run boolean;
  v_has_member_run boolean;
  v_member integer;
  v_member_role text;
  v_join_recovered boolean;
  v_kind text;
  v_subject text;
  v_episode bigint;
  v_open bigint;
  v_queue_phase text;
  v_rejudge_review boolean;
  v_fresh boolean;
  v_claim_state text;
  v_released boolean;
  v_same_tree boolean;
  v_released_owed boolean;
  v_given bigint;
  v_delivered_rows bigint[];
  v_claim_prefix text;
  v_own_claim text;
  v_work text;
  v_takes_unnamed boolean;
  v_agent text;
  v_round_named boolean;
  v_payload jsonb;
  v_ref jsonb;
  v_keep_queue boolean;
  v_queue_delivered boolean;
  v_owner text;
  v_state jsonb;
  v_entries jsonb;
  v_highest jsonb;
  v_at bigint;
  v_point bigint;
  v_work_point bigint;
  v_deadline bigint;
  v_due bigint;
  v_point_name text;
  v_from text;
  v_detail jsonb;
  v_wait_at timestamptz;
  v_wait_owner text;
  v_wait_phase text;
  v_start_episode bigint;
begin
  for w in select * from obsolete_hold_tasks order by project, issue, task loop
    -- A step whose next steps run together with it (plan_steps.together) leads a group whose join
    -- waits for each member past it to report (plan_tasks.join_reported). This release cannot
    -- complete such a join, whatever the member's claim: the workflow core ends a run at a place its
    -- task does not stand at (core/workflow's runOver) and withdraws the obligation owed for it, and
    -- the task stands at its lead's place.
    if w.running_kind = 'step' then
      select s.position, s.role into v_member, v_member_role from plan_steps s
      where (s.issue,s.generation,s.task)=(w.issue,w.generation,w.task) and s.position > w.position
        and not s.position = any(w.join_reported)
        and not exists (select 1 from plan_steps g where (g.issue,g.generation,g.task)=(w.issue,w.generation,w.task)
          and g.position > w.position and g.position <= s.position and not g.together)
      order by s.position limit 1;
      if found then
        raise exception 'obsolete hold has a joined member this release cannot restart: %/%/% (role %, generation %)',
          w.issue,w.task,v_member,v_member_role,w.generation;
      end if;
    end if;
    if w.running_kind = '' or w.kept_child_wait or w.step_wait not in ('', 'agent')
      or w.step_wait = 'agent' and w.agent_wait_effect > 0 then
      continue;
    end if;

    select count(*) into v_steps from plan_steps s where (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task);
    with sinks as (
      select t.task from plan_tasks t where t.issue = w.issue and t.generation = w.generation
        and not exists (select 1 from plan_tasks o where o.issue = t.issue and o.generation = t.generation
          and t.task = any(o.needs))
    )
    select count(*) <> 1 or coalesce(bool_or(task = w.task), false) into v_merges from sinks;
    if w.running_kind = 'step' and w.position not between 1 and v_steps
      or w.running_kind in ('retro', 'merge') and not v_merges then
      raise exception 'obsolete hold has no current line place: issue %, generation %, task %, kind %, position %',
        w.issue, w.generation, w.task, w.running_kind, w.position;
    end if;

    v_group_end := w.position;
    if w.running_kind = 'step' then
      select coalesce(min(s.position) - 1, v_steps) into v_group_end
      from plan_steps s where (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task)
        and s.position > w.position and not s.together;
      select coalesce(p.phase, 'step') into strict v_queue_phase
      from plan_steps s left join obsolete_hold_phases p on p.role = case when s.agent_key = 'owner' then 'architect' else s.role end
      where (s.issue, s.generation, s.task, s.position) = (w.issue, w.generation, w.task, w.position);
    else
      v_queue_phase := case w.running_kind when 'merge' then 'merging' else 'retro' end;
    end if;
    v_claim_prefix := 'legion-' || w.project_token || '-' || lower(w.issue) || '-';
    -- Work queued before starts and deliveries named their plan task is the default task's alone,
    -- where that task runs the default steps and has no sibling.
    v_takes_unnamed := w.task='default' and w.steps_by_default
      and not exists (select 1 from plan_tasks other where other.issue=w.issue and other.generation=w.generation and other.task<>w.task);
    v_join_recovered := false;
    select exists (select 1 from step_starts s
      where (s.issue,s.generation,s.task,s.kind) = (w.issue,w.generation,w.task,w.running_kind)
        and s.place between w.position and v_group_end and s.run = 'open') into v_has_member_run;

    for m in
      select s.position as position, s.position as place,
        case when s.agent_key = 'owner' then 'architect' else s.role end as role,
        coalesce(p.phase, 'step') as phase, s.agent_key, s.position as agent_position
      from plan_steps s left join obsolete_hold_phases p on p.role = case when s.agent_key = 'owner' then 'architect' else s.role end
      where w.running_kind = 'step' and (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task)
        and s.position between w.position and v_group_end
      union all
      select 0, v_steps + case when w.running_kind = 'merge' and not w.beside_merge then 2 else 1 end,
        case w.running_kind when 'merge' then 'merger' else 'implementer' end,
        v_queue_phase, implementation.agent_key, implementation.position
      from (values (1)) as synthetic(n) left join lateral (
        select s.agent_key, s.position from plan_steps s where (s.issue, s.generation, s.task) = (w.issue, w.generation, w.task)
          and w.running_kind = 'retro' and s.type = 'implementation' order by s.position desc limit 1
      ) implementation on true
      where w.running_kind in ('merge', 'retro')
      order by position
    loop
      if m.role = 'architect' or w.running_kind = 'step' and m.position = any(w.join_reported) then
        continue;
      end if;
      v_rejudge_review := w.running_kind='step' and m.phase='reviewing' and m.role='reviewer';
      v_fresh := false;
      select * into r from step_starts s where (s.issue,s.generation,s.task,s.kind,s.place) =
        (w.issue,w.generation,w.task,w.running_kind,m.position) order by s.starts desc limit 1;
      -- A step held before its start (step_wait 'agent') waits at a new visit, so no run at its place
      -- is of the visit the wait stands for.
      v_has_run := found and w.step_wait <> 'agent';
      if w.running_kind in ('merge','retro') and w.hold_reason='children' then
        select e.processed_at into v_wait_at from processed_events e where e.source='retro-held-entered'
          and e.event_id=format('%s:%s:%s:%s',w.issue,w.generation,w.task,coalesce(r.starts,0));
        if v_has_run and r.run='ended' then
          -- A task held for its children at its retro or merge has no run of the visit the hold
          -- stands for: the hold took the place of that start, and a retro done in this visit moved
          -- the task past its retro. So an ended run there is an earlier visit's, marked or not
          -- (releases before retro-held-entered held with no mark), and no permission to resend
          -- that visit's entry. The mark's time, where one stands, still dates the wait.
          v_has_run := false;
        end if;
      else
        v_wait_at := null;
      end if;
      if v_has_run and r.role <> m.role then
        raise exception 'obsolete hold run does not match the current member: issue %, generation %, task %, place %, role % (run role %)',
          w.issue, w.generation, w.task, m.position, m.role, r.role;
      end if;
      -- A technical handoff is not the review round's outcome. Only the ordinary round judge
      -- can decide whether an open reviewer still has work; a joined report already taken is
      -- excluded above by its member position.
      -- phases.completed_at is never null: a row not yet completed holds the zero time
      -- (migration 0026_phase_completed_at), so only a later time is a completion.
      if not v_rejudge_review and (v_has_run or w.running_kind='step') and w.step_wait <> 'agent' and exists (
        select 1 from phases p where (p.issue,p.step_task,p.step_place,p.role) = (w.issue,w.task,m.position,m.role)
          and p.completed_at > '0001-01-01 00:00:00+00') then
        continue;
      end if;

      if w.running_kind = 'retro' and w.retro_opened_at is not null then
        continue;
      end if;
      if w.running_kind = 'retro' and w.beside_merge then
        raise exception 'obsolete hold names a retro beside its merge at a serial place: issue %, generation %, task %',
          w.issue, w.generation, w.task;
      end if;
      if not v_has_run and w.running_kind in ('merge','retro') and w.step_wait <> 'agent' then
        -- ReconcileChildrenWait rereads the default task's actual inputs and composes the start
        -- from the retained final reports. The old hold did not keep that start as task text.
        v_wait_at := coalesce(v_wait_at,w.held_at,w.moved_at);
        if v_wait_at is null then
          raise exception 'obsolete hold before terminal start has no saved hold time: issue %, generation %, task %, place %',
            w.issue,w.generation,w.task,v_queue_phase;
        end if;
        update issues set children_wait_start=v_queue_phase,children_wait_owner=w.task,
          children_wait_since=v_wait_at,children_wait_children=array[]::text[],
          children_wait_task='',children_wait_reason=''
          where key=w.issue and generation=w.generation and children_wait_start is null;
        if not found then
          select i.children_wait_owner,i.children_wait_start into v_wait_owner,v_wait_phase from issues i where i.key=w.issue;
          raise exception 'obsolete terminal start cannot replace another child-input wait: issue %, generation %, task %, place %, existing owner %, existing place %',
            w.issue,w.generation,w.task,v_queue_phase,v_wait_owner,v_wait_phase;
        end if;
        continue;
      end if;
      -- The claim of the run at this place. One the idle rule released holds the entry it was given
      -- in its own tree, or a later one, and is sent its run's entry otherwise, as a failed claim is
      -- (admit's entryCovered).
      if v_has_run then
        select c.state, case when c.role = m.role then c.given_entry else coalesce((c.role_entries->m.role->>'given')::bigint,0) end,
          c.delivered_rows, c.state = 'suspended' and c.suspended_by = 'released', c.tree = w.tree
          into v_claim_state,v_given,v_delivered_rows,v_released,v_same_tree from claims c where c.token = r.claim;
        v_released_owed := coalesce(v_released,false) and not (v_given > r.entry or v_same_tree and v_given = r.entry);
      end if;
      if w.sinks_held then
        -- The issue's hold for its plan's unrecorded needs stands: the task is released below, and
        -- the version that ends the hold starts what then stands with no open run. A group's lead,
        -- the one member that gets here (every member past it reported, above), on its open run
        -- under a claim the hold failed, or one the idle rule released that is owed its run's entry
        -- (v_released_owed), is still the member the hold stopped, as without that hold.
        if v_has_run and r.run = 'open' and v_group_end > w.position
          and (v_claim_state = 'failed' or v_released_owed) then
          v_join_recovered := true;
        end if;
        continue;
      end if;
      if v_has_run and w.running_kind='merge' then
        select * into v_pr from pull_requests p where p.issue=w.issue and lower(p.repo)=lower(r.pr_repo) and p.number=r.pr_number;
        if v_pr.state='merged' then
          -- The normal merge reader takes an own merge. A stacked merge likewise starts no worker.
          continue;
        end if;
      end if;
      if v_has_run and r.run = 'ended' then
        continue;
      end if;
      if v_has_run and (r.run <> 'open' or r.entry <= 0) then
        raise exception 'obsolete hold has no numbered current entry: issue %, generation %, task %, place %, run %, entry %',
          w.issue, w.generation, w.task, m.position, r.run, r.entry;
      end if;

      if v_has_run then
        if w.generation <= 0 or not starts_with(r.claim, v_claim_prefix) or length(r.claim) = length(v_claim_prefix) then
          raise exception 'obsolete hold has invalid current entry identity: issue %, generation %, task %, place %, claim %, entry %',
            w.issue,w.generation,w.task,m.position,r.claim,r.entry;
        end if;
        if r.branch is distinct from w.work_branch then
          raise exception 'obsolete hold run has another branch: issue %, generation %, task %, place %, saved %, current %',
            w.issue,w.generation,w.task,m.position,r.branch,w.work_branch;
        end if;
        if exists (select 1 from core_live_obligations l join core_effects e
          on e.core = l.core and e.subject = l.issue and e.id = l.episode
          where l.core='workflow' and l.project=w.project and l.issue=w.issue and l.generation=w.generation and l.kind='step'
            and e.effect->'Workflow'->'Owe' @> jsonb_build_object('Task',w.task,'Place',m.place,'Role',m.role)
            and (e.effect->'Workflow'->'Owe'->>'Entry')::bigint > r.entry) then
          continue;
        end if;
        v_kind := 'step';
        v_subject := format('%s/%s/%s/%s/%s', w.issue,w.task,m.place,m.role,r.entry);
        v_own_claim := v_claim_prefix || m.role;
        select * into v_start from outbox o where o.issue=w.issue and o.kind='supervise'
          and o.payload @> jsonb_build_object('op','start','tree',w.tree,'role',m.role,'generation',w.generation,'entry',r.entry,'phase',v_queue_phase)
          and coalesce(nullif(o.payload->>'claim',''),v_own_claim) = r.claim
          and coalesce(nullif(o.payload->>'branch',''),'legion/' || w.issue) = w.work_branch
          and (o.payload->>'planTask'=w.task or coalesce(o.payload->>'planTask','')='' and v_takes_unnamed)
          and nullif(o.payload->>'task','') is not null
          order by (o.id=any(coalesce(v_delivered_rows,'{}'::bigint[]))),o.id limit 1;
        v_queue_delivered := v_start.id = any(coalesce(v_delivered_rows,'{}'::bigint[]));
        v_keep_queue := v_start.id is not null and not v_queue_delivered
          and not coalesce((v_start.payload->>'resumeTask')::boolean,false)
          and (v_claim_state is distinct from 'failed' or not coalesce((v_start.payload->>'ruleResume')::boolean,false))
          and (coalesce(v_given,0) < r.entry or coalesce((v_start.payload->>'resendEntry')::boolean,false));
        if v_group_end > w.position and coalesce(v_claim_state,'') <> 'failed' and not v_released_owed and not v_keep_queue then
          -- A group's lead still on its own entry, under a claim the hold did not stop, keeps it: a
          -- task-wide hold does not say to take that work back.
          continue;
        end if;
        v_join_recovered := true;
        select * into v_pending from pending_task_deliveries p where p.claim_token=r.claim and p.generation=w.generation
          and p.entry=r.entry and p.phase=v_queue_phase and (p.role=m.role or p.role='' and exists (
            select 1 from claims c where c.token=r.claim and c.role=m.role))
          and not p.news_only
          and coalesce(nullif(p.branch,''),'legion/' || w.issue)=w.work_branch
          and (p.plan_task=w.task or p.plan_task='' and v_takes_unnamed);
        v_work := coalesce(nullif(v_start.payload->>'task',''),nullif(r.entry_task,''),nullif(v_pending.task,''));
        v_round_named := case when v_start.id is not null then coalesce((v_start.payload->>'roundNamed')::boolean,false)
          when r.entry_task <> '' then m.role = 'reviewer' or m.phase = 'step'
          else coalesce(v_pending.round_named,false) end;
        v_agent := case when m.agent_position is null or m.agent_key = 'owner' then null
          when m.agent_key <> '' then 'key:' || m.agent_key else format('step:%s:%s',m.agent_position,w.task) end;
      else
        if v_group_end > w.position and v_has_member_run then
          -- A group's lead with no run of its own while a run of its group stays open: every member
          -- past it reported (above), and the lead gets no wait of its own.
          continue;
        end if;
        if w.running_kind not in ('step','retro') or (w.step_wait = '' and w.start_task = '' and w.start_reason = ''
          and w.start_report = '' and w.step_wait_from = '' and not w.start_first and not w.start_pull_known) then
          -- A step the release before entered before runs were recorded, and held with no start
          -- saved, keeps its entry on the role's phases row alone, not completed (the completion
          -- skip above took a completed row). That entry stands: the boot opens the run that
          -- release started (workflow's OpenUncountedRuns), and the ordinary entry repair sends
          -- that entry's work. Nothing is written here, so no new entry is raised for it.
          if w.running_kind = 'step' and exists (
            select 1 from phases p where (p.issue,p.step_task,p.step_place,p.role) = (w.issue,w.task,m.position,m.role)
              and p.entry > 0) then
            continue;
          end if;
          -- A step no entry of its role reached, held with no start saved, has nothing of the release
          -- before to keep: it waits for its agent below as a step held before its start does, and
          -- its start carries no move back, reason or report, as that release's retry started it.
          -- That retry entered the step at once where its agent was free (the core's enterFresh), so
          -- the wait's work point is due at once: the outbox's first sweep hands the free agent on,
          -- and a busy agent's start waits behind it as any held start does.
          if w.running_kind <> 'step' then
            raise exception 'obsolete hold before a worker entry has no saved wait inputs: issue %, generation %, task %, kind %, place %',
              w.issue,w.generation,w.task,w.running_kind,m.position;
          end if;
          v_fresh := true;
        end if;
        v_kind := 'start';
        v_subject := format('%s/%s/%s/%s/agent-wait',w.issue,w.task,m.place,m.role);
        v_keep_queue := false;
        v_join_recovered := true;
      end if;

      -- Find the table episode first, not a bare projection or a row with a convenient subject.
      select t.state into v_state from core_obligation_tables t where t.core='workflow' and t.project=w.project for update;
      select count(*),min((e->'ID'->>'Episode')::bigint) into v_count,v_open
      from jsonb_array_elements(coalesce(nullif(v_state->'Table'->'Entries','null'::jsonb),'[]'::jsonb)) e
      where e->'ID'->>'Kind'=v_kind and e->'ID'->>'Subject'=v_subject;
      if v_count > 1 or (select count(*) from core_live_obligations l where l.core='workflow' and l.project=w.project
        and l.kind=v_kind and l.subject=v_subject) <> v_count then
        raise exception 'inconsistent obsolete hold obligation: project %, issue %, generation %, subject %',w.project,w.issue,w.generation,v_subject;
      end if;
      if v_open is not null and not exists (select 1 from core_live_obligations l where l.core='workflow' and l.project=w.project
        and l.issue=w.issue and l.generation=w.generation and l.kind=v_kind and l.subject=v_subject and l.episode=v_open) then
        raise exception 'obsolete hold obligation has no matching live projection: issue %, generation %, subject %, episode %',
          w.issue,w.generation,v_subject,v_open;
      end if;
      if v_kind='step' and v_open is not null and (not exists (select 1 from core_effects e
        where e.core='workflow' and e.subject=w.issue and e.id=v_open and e.kind in ('owe_entry','owe_task')
          and e.effect @> jsonb_build_object('Part','workflow','Issue',w.issue,'Workflow',jsonb_build_object('ID',v_open,'Kind',e.kind,
            'Owe',jsonb_build_object('Claim',r.claim,'Task',w.task,'Place',m.place,'Role',m.role,'Entry',r.entry))))
        or exists (select 1 from core_events e where e.core='workflow' and e.subject=w.issue and e.key='delivered:' || v_open)) then
        raise exception 'obsolete hold obligation has no matching undelivered detail: issue %, generation %, subject %, episode %',
          w.issue,w.generation,v_subject,v_open;
      end if;
      if v_kind='step' and v_keep_queue and (v_open is null or v_rejudge_review)
        and coalesce((v_start.payload->>'owedEffect')::bigint,0)=0 then
        continue;
      end if;
      if v_kind='step' and v_open is not null and (v_keep_queue or v_queue_delivered and v_pending.claim_token is not null
        and (v_pending.confirmed_at is null or v_claim_state='working')) and v_start.payload @> jsonb_build_object(
        'owedEffect',v_open,'obligationGeneration',w.generation,'obligation',jsonb_build_object('kind',v_kind,'subject',v_subject,'episode',v_open)) then
        continue;
      end if;
      if v_kind='step' and v_start.id is not null then
        v_start_episode := coalesce((v_start.payload->>'owedEffect')::bigint,0);
        if v_start_episode<>0 and not coalesce(v_start.payload @> jsonb_build_object('owedEffect',v_open,'obligationGeneration',w.generation,
          'obligation',jsonb_build_object('kind',v_kind,'subject',v_subject,'episode',v_open)),false)
          and not (v_queue_delivered and exists (select 1 from core_events e where e.core='workflow'
            and e.subject=w.issue and e.key='delivered:' || v_start_episode)) then
          raise exception 'obsolete hold start names another episode: issue %, generation %, subject %, row %',
            w.issue,w.generation,v_subject,v_start.id;
        end if;
      end if;

      v_episode := v_open;
      if v_episode is null then
        -- Both counters advance as their own writers do. A project's point keys outlive its table.
        insert into core_obligation_tables (core,project,state) values ('workflow',w.project,'{"Table":{},"Issues":null}'::jsonb)
          on conflict (core,project) do nothing;
        select t.state,t.now into v_state,v_at from core_obligation_tables t
          where t.core='workflow' and t.project=w.project for update;
        insert into core_subjects (core,subject,now,minted) values ('workflow',w.issue,0,0) on conflict (core,subject) do nothing;
        select greatest(v_at,s.now,floor(extract(epoch from clock_timestamp())*1000)::bigint),s.minted+1 into v_at,v_episode
          from core_subjects s where s.core='workflow' and s.subject=w.issue for update;
        v_from := 'point:' || w.project || ':';
        select greatest(coalesce((v_state->'Table'->>'LastEffect')::bigint,0),
          (select max(substr(e.key,length(v_from)+1)::bigint) from core_events e where e.core='workflow' and starts_with(e.key,v_from)
            and substr(e.key,length(v_from)+1) ~ '^[0-9]+$'),
          (select max((o.payload->>'id')::bigint) from outbox o where o.kind='core_point'
            and o.payload @> jsonb_build_object('core','workflow','project',w.project))) into v_point;
        v_entries := coalesce(nullif(v_state->'Table'->'Entries','null'::jsonb),'[]'::jsonb);
        v_highest := coalesce(nullif(v_state->'Table'->'Highest','null'::jsonb),'[]'::jsonb);
        if exists (select 1 from jsonb_array_elements(v_highest) h where h->>'Kind'=v_kind and h->>'Subject'=v_subject
          and (h->>'Episode')::bigint >= v_episode) then
          raise exception 'obsolete hold would reuse a spent obligation episode: issue %, subject %, episode %',w.issue,v_subject,v_episode;
        end if;
        with recursive ancestry(key,parent,seen,depth) as (
          select i.key,i.parent,array[i.key],0 from issues i where i.key=w.issue
          union all
          select i.key,i.parent,a.seen || i.key,a.depth+1 from ancestry a join issues i on i.key=a.parent
          where a.key <> w.tree and i.tree=w.tree and not i.key=any(a.seen)
        )
        select coalesce((select a.key from ancestry a where a.key=w.tree or exists (select 1 from claims c
          where c.token='legion-' || w.project_token || '-' || lower(a.key) || '-architect'
            and c.state not in ('failed','retired') and (c.state <> 'suspended' or c.suspended_by='released'))
          order by a.depth limit 1),w.tree) into v_owner;
        v_owner := case when v_owner ~ '^[A-Z][A-Z0-9]*-[0-9]+$' then 'legion-' || w.project_token || '-' || lower(v_owner) || '-architect' else '' end;
        v_work_point := v_at + case when v_kind='step' then 120000 else 900000 end;
        v_deadline := v_work_point + 1900000;
        if v_fresh then
          -- The fresh start's agent is handed on at once where it is free; its deadline stays the
          -- one its bound gives it.
          v_work_point := v_at;
        end if;
        v_entries := v_entries || jsonb_build_array(jsonb_build_object(
          'ID',jsonb_build_object('Kind',v_kind,'Subject',v_subject,'Episode',v_episode),'Owner',v_owner,'Created',v_at,
          'WorkPoint',v_work_point,'AlertPoint',v_deadline-20000,'OutagePoint',v_deadline-10000,'Deadline',v_deadline,
          'WorkDue',false,'OwnerTold',false,'Alerted',false,'Outage',0));
        if exists (select 1 from jsonb_array_elements(v_highest) h where h->>'Kind'=v_kind and h->>'Subject'=v_subject) then
          select jsonb_agg(case when value->>'Kind'=v_kind and value->>'Subject'=v_subject
            then jsonb_set(value,'{Episode}',to_jsonb(v_episode)) else value end order by ordinality) into v_highest
          from jsonb_array_elements(v_highest) with ordinality;
        else
          v_highest := v_highest || jsonb_build_array(jsonb_build_object('Kind',v_kind,'Subject',v_subject,'Episode',v_episode));
        end if;
        update core_obligation_tables t set now=v_at,
          state=jsonb_set(t.state,'{Table}',t.state->'Table' || jsonb_build_object('Entries',v_entries,'Highest',v_highest,'LastEffect',v_point+3))
          where t.core='workflow' and t.project=w.project;
        update core_subjects s set now=v_at,minted=v_episode+1 where s.core='workflow' and s.subject=w.issue;
        if v_kind='step' then
          v_detail := jsonb_build_object('Part','workflow','Issue',w.issue,'Workflow',jsonb_build_object('ID',v_episode,
            'Kind','owe_entry','Owe',jsonb_build_object('Claim',r.claim,'Role',m.role,'Task',w.task,'Place',m.place,
              'Phase',m.phase,'Entry',r.entry,'MovedBack',r.entry_moved_back)));
          insert into core_effects(core,subject,id,kind,effect) values ('workflow',w.issue,v_episode,'owe_entry',v_detail);
        end if;
        insert into core_live_obligations(core,project,issue,generation,kind,subject,episode)
          values ('workflow',w.project,w.issue,w.generation,v_kind,v_subject,v_episode);
        foreach v_point_name in array array['work','alert','outage'] loop
          v_point := v_point+1;
          v_due := case v_point_name when 'work' then v_work_point when 'alert' then v_deadline-20000 else v_deadline-10000 end;
          insert into outbox(kind,issue,payload,attempts,next_at,last_error)
          values ('core_point',w.issue,jsonb_build_object('core','workflow','project',w.project,'id',v_point,'due',v_due,
            'obligation',jsonb_build_object('kind',v_kind,'subject',v_subject,'episode',v_episode),'point',v_point_name),
            0,to_timestamp(v_due/1000.0),'');
        end loop;
      end if;
      if v_kind='start' then
        update plan_tasks set step_wait='agent',step_wait_since=coalesce(w.step_wait_since,w.held_at,now()),agent_wait_effect=v_episode
          where issue=w.issue and generation=w.generation and task=w.task;
        continue;
      end if;
      if v_rejudge_review then
        -- Do not queue a new reviewer start ahead of the ordinary judgement of this round.
        continue;
      end if;
      if v_work is null then
        -- Legacy entered work can have an entry number but no retained prompt. Do not write an
        -- invalid empty start; the ordinary entry repair can render from this exact open episode.
        continue;
      end if;

      v_ref := jsonb_build_object('owedEffect',v_episode,'obligationGeneration',w.generation,
        'obligation',jsonb_build_object('kind',v_kind,'subject',v_subject,'episode',v_episode));
      if v_start.id is not null then
        v_payload := v_start.payload || v_ref || jsonb_build_object('resendEntry',true,'planTask',w.task);
        -- A resend must deliver this numbered entry, not the level-resume entry-zero handshake.
        v_payload := v_payload - 'resumeTask' - 'ruleResume';
        if not v_queue_delivered then
          -- No claim has accepted this row. Its delivery ID, wait order and attempts stay put.
          update outbox set payload=v_payload where id=v_start.id;
          continue;
        end if;
        -- A resend is deduplicated by row ID. Keep the accepted row for ordinary lease replay;
        -- new work would be declined unless it had an ID the claim had not accepted.
      else
        v_payload := jsonb_strip_nulls(jsonb_build_object('op','start','tree',w.tree,'role',m.role,
          'claim',nullif(r.claim,v_own_claim),'task',v_work,'planTask',w.task,'generation',w.generation,'phase',v_queue_phase,
          'entry',r.entry,'resendEntry',true,'roundNamed',nullif(v_round_named,false),'agent',v_agent,
          'branch',nullif(w.work_branch,'legion/' || w.issue),
          'needsSlot',case when v_queue_phase in ('planning','implementing','testing','reviewing','step')
              or v_queue_phase in ('accepting','retro','merging') and w.slot_binding_tree=w.tree and w.slot_binding_generation=w.generation
            then true end,
          'startAt', case when w.next_change=w.generation
              and w.work_branch='legion/' || w.issue and w.next_change_start_number>0
              and coalesce(nullif(w.next_change_start_base,''),nullif(w.default_branch,'')) is not null
            then jsonb_build_object('bookmark',w.work_branch,'base',coalesce(nullif(w.next_change_start_base,''),w.default_branch),
              'mergedHead',nullif(w.next_change_start_head,'')) end)) || v_ref;
      end if;
      insert into outbox(kind,issue,payload,attempts,next_at,last_error,created_at)
      values ('supervise',w.issue,v_payload,coalesce(v_start.attempts,0),coalesce(v_start.next_at,now()),
        coalesce(v_start.last_error,''),coalesce(v_start.created_at,now()));
    end loop;
    if v_group_end>w.position and v_has_member_run and not v_join_recovered and not exists (
      select 1 from plan_steps s where (s.issue,s.generation,s.task)=(w.issue,w.generation,w.task)
        and s.position between w.position and v_group_end and not s.position=any(w.join_reported)
        and not exists (select 1 from step_starts member_run join claims c on c.token=member_run.claim
          cross join lateral (select case when c.role=member_run.role then c.given_entry
            else coalesce((c.role_entries->member_run.role->>'given')::bigint,0) end as given) g
          where (member_run.issue,member_run.generation,member_run.task,member_run.kind,member_run.place)=(s.issue,s.generation,s.task,'step',s.position)
            and member_run.run='open' and (c.state in ('ready','working','idle','launching','registered','shim_connected')
              or c.state='suspended' and c.suspended_by='released'
                and (g.given>member_run.entry or c.tree=w.tree and g.given=member_run.entry)))) then
      -- The lead, the one member whose report the join may lack (every member past it reported,
      -- above), holds its open run under a live claim, or one the idle rule released that holds its
      -- entry, or the join took its report too; no claim needs a new start.
      continue;
    elsif v_group_end>w.position and v_has_member_run and not v_join_recovered then
      -- No member is the one the hold stopped, yet the lead, the one member the join has not taken a
      -- report of (above), holds no open run under a live claim or one released at its entry,
      -- whatever the issue's hold.
      raise exception 'obsolete hold cannot identify the interrupted joined member: issue %, generation %, task %, group %–%',
        w.issue,w.generation,w.task,w.position,v_group_end;
    end if;
  end loop;
end $$;

update plan_tasks t set state=case when t.running_kind='' then 'waiting' else 'running' end,
  hold_reason='',hold_origin_unknown=false
from obsolete_hold_tasks h where (t.issue,t.generation,t.task)=(h.issue,h.generation,h.task);

-- A task released beneath a hold for its plan's unrecorded needs whose step waits for its agent
-- with no held start behind it: the core's loader builds no waiter for that wait, and nothing above
-- writes a held start beneath the hold, so the wait ends here with what its start kept (the
-- record's endsStepWait), and the version that ends the hold starts the step.
update plan_tasks t set step_wait='',step_wait_since=null,start_reason='',step_wait_from='',start_report='',start_task='',
  start_moved_back=false,start_fresh=false,start_readmission=null,start_pull_known=false,start_pull_repo='',
  start_pull_number=0,start_first=false
from obsolete_hold_tasks h where (t.issue,t.generation,t.task)=(h.issue,h.generation,h.task)
  and h.sinks_held and t.step_wait='agent' and t.agent_wait_effect=0;

-- A copy held for an owner's stop of a task that ranked first is recomputed too: a task this
-- migration released and that runs stands the issue at its phase, and with none running the
-- stopped task keeps the copy held for its stop. A held copy is held from the phase of its task's
-- place, admitted at no act, or from no phase where the task's hold came from none the record knows
-- (plan_tasks.hold_origin_unknown), as record.TaskStanding gives it. A copy at awaiting_children
-- is recomputed too: with the wait's owner set aside, a task this migration released beside the
-- wait and that runs stands the issue at its phase, where admission gives its start a slot, and with
-- none running the copy stays at awaiting_children. An issue held for its plan's unrecorded needs
-- keeps its copy: the workflow core writes it again at the boot.
with standing as (
  select h.issue,h.generation,h.held_copy,h.old_place,
    best.state,best.phase,best.hold_reason,best.role,best.origin_unknown,i.children_wait_start is not null as child_wait,
    not h.unplanned as planned
  from obsolete_hold_issues h join issues i on i.key=h.issue and i.generation=h.generation and not h.sinks_held
  left join lateral (
    select t.state, (case t.running_kind when 'retro' then 'retro' when 'merge' then 'merging'
      when 'step' then coalesce(p.phase,'step') else 'admitted' end) as phase,
      case when t.state='stopped' then 'task-stopped' else t.hold_reason end as hold_reason,
      case when t.running_kind='step' then s.role end as role, t.hold_origin_unknown as origin_unknown
    from plan_tasks t left join plan_steps s on (s.issue,s.generation,s.task,s.position)=(t.issue,t.generation,t.task,t.position)
    left join obsolete_hold_phases p on p.role=case when s.agent_key='owner' then 'architect' else s.role end
    where (t.issue,t.generation)=(h.issue,h.generation) and t.state in ('running','held','stopped')
      and (i.children_wait_start is null or t.task<>i.children_wait_owner)
    order by (t.state='running') desc,
      case t.running_kind when 'retro' then 6 when 'merge' then 7 when 'step' then coalesce(p.rank,2) else 0 end,
      t.task collate "C" limit 1
  ) best on true
), released as (
  select s.*,
    case when s.state='running' then s.phase
      when s.child_wait then 'awaiting_children'
      when s.state in ('held','stopped') then 'held'
      when not s.planned and s.held_copy then s.old_place
      else 'admitted' end as new_phase
  from standing s
)
update issues i set phase=r.new_phase,
  held_from=case when r.new_phase='held' and not coalesce(r.origin_unknown,false) then r.phase end,
  hold_reason=case when r.new_phase='held' then nullif(r.hold_reason,'') end,
  observed_step_role=case when r.new_phase='step' then coalesce(r.role,'') else '' end
from released r where (i.key,i.generation)=(r.issue,r.generation)
  and (r.held_copy or i.phase in ('held','awaiting_children','planning','implementing','testing','reviewing','step','accepting','retro','merging'));

-- Neither old notice can be decoded after its writer and kind are removed. Their queue rows are
-- not the approval or workflow records that prompted them.
delete from outbox where kind='notice' and payload->>'kind' in ('resting-root','retro-held');
