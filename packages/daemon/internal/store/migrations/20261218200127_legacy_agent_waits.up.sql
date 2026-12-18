-- 20261218200127_legacy_agent_waits.up.sql — the waits for an agent the release before the workflow
-- core kept, given the held start the core keeps for one, once, at the deploy.
--
-- The release before kept a step's wait for its busy agent on the task's row alone:
-- plan_tasks.step_wait = 'agent' and step_wait_since (workflow's waitForAgent, main 689380f4
-- workflow/effects_starts.go:325-331). Migration 20261217084907_core_agent_wait gave every row
-- agent_wait_effect = 0. The workflow core's loader builds a waiter only where agent_wait_effect names
-- an open start obligation of the issue's generation with the subject
-- <issue>/<task>/<place>/<role>/agent-wait (corerun/workflowcore/settle_inputs.go:136-143), and the
-- hand-on releases only waiters, so such a row would wait for ever. This migration writes, for each
-- running row of the issue's current generation with step_wait = 'agent' and agent_wait_effect = 0,
-- what the core's busy entry writes for its own wait (core/workflow/agent_wait.go, waitAgent), the
-- loader contract on migrated rows (the copy's Cores/Workflow/LegacyWaits.lean, Migrated and
-- MigratedHold). It writes nothing for any other row.
--
-- The release before wrote such a wait at a step or at a retro (main 689380f4 record/plan.go:814-819,
-- StepOfPlace: the retro is run by the task's last step of the type implementation), never at a merge
-- or at a step of the key owner (workflow/effects_starts.go:345-358). The core's place of the task is
-- the loader's (corerun/workflowcore/line.go:30-46 and :76-100): a step at position p of its plan's n
-- steps is place p; the retro is place n + 1 where the task's line holds it, which is where the task
-- merges (its plan's one task no task needs, or, where the plan has not exactly one, any task at its
-- retro or merge) and the run does not walk the retro beside the merge (run_retros.retro_beside_merge
-- true); place 0 otherwise. The role at that place is record.PlaceRole's (record_running.go:298-311):
-- the implementer at the retro, at a step the architect where the step's agent is the key owner
-- (plan_steps.agent_key 'owner'), else the step's role. The claim is the loader's to read
-- (events.go:216-222, the owner's architect at an owner's retro); the migration writes none.
--
-- A. The task stands at a place of its line (1 or above). With e the issue subject's
-- core_subjects.minted + 1 (the row inserted with now 0 and minted 0 where it is absent) and minted
-- raised to e + 1, as the core's await_agent (e) and its open (e + 1) mint them:
--   - plan_tasks.agent_wait_effect = e; step_wait, step_wait_since and the kept start (start_*,
--     step_wait_from) stay as the release before wrote them, so the queue keeps its order;
--   - the project's obligation table (core_obligation_tables, created as the composed runner's
--     LockComposition creates it where it is absent) opens the start obligation (kind 'start',
--     subject <issue>/<task>/<place>/<role>/agent-wait, episode e), its owner the issue's owning
--     architect claim, its work limit core.StartBound, at the runner time at = the greatest of the
--     table's now, the subject's now and the clock, and the table's now becomes at;
--   - the obligation's live projection (core_live_obligations) at the issue's generation;
--   - its three points, each a core_point outbox row due at its point, under the ids the table mints
--     for its ask_point effects.
-- B. The task stands at place 0 (a merge, a step position past its plan's steps, or a retro its line
-- does not hold): the core holds no wait there (settle_inputs.go:113-116), so the wait is cleared
-- (step_wait '' and step_wait_since null), as the core's own clear of Task.Wait writes it
-- (corerun/workflowcore/save.go). The release before writes no wait at a merge, and gives the retro
-- beside the merge through openRetroOn, with no wait (workflow/retro.go:428-452).
-- The migration writes no owed task, no withdrawal and no other column, and it records each wait it
-- gave a held start in legacy_agent_waits_migrated, which its way back reads.
--
-- It is a snapshot. It restates, frozen at this migration, what the Go of the release it ships with
-- does, and depends on no application code that changes later: the composed table's limits
-- (core/daemon/table.go:63-71, DefaultLimits: runner 10 s, turn 60 s, start 3600 s, work limit of
-- core.StartBound 900 s; Budget :84-87, start + 2 turns + 5 runners) and its open (:305-332: the
-- work point at + the work limit, the deadline the work point + the budget, the controller point the
-- deadline less start/2 + turn + 3 runners, the outage point the deadline less a runner, Highest
-- raised, three ask_point effects); the JSON of the composed state (core/daemon/workflow.go:14-17,
-- table.go:106-138, saved by corerun/workflowcore/composed.go:218-224) and of a core_point row
-- (record/outbox_core_point.go:19-26); the owner walk (record/owning_architect.go OwningIssue: up
-- the issue's parents inside its tree to the first issue whose architect claim holds its role, else
-- the tree root; supervise/machine.go:8412-8420 HoldsRole); and the claim token
-- (claim/token.go:39 and ProjectToken :48-58: legion-<project lowercased, alphanumerics only>-<issue
-- key lowercased>-<role>). A run with no plan rows has no plan_tasks row, so it holds no such wait.
--
-- A rollback to the release before can write new legacy waits; this migration does not run again,
-- and its way back gives each wait it migrated back to that release.
--
-- Way back, with every daemon sharing this database stopped, before the way back of
-- 20261217084907_core_agent_wait:
--
-- begin;
-- delete from outbox o using legacy_agent_waits_migrated m
--   where o.kind = 'core_point' and o.payload @> jsonb_build_object('core', 'workflow', 'obligation',
--     jsonb_build_object('kind', 'start', 'subject', m.subject, 'episode', m.episode));
-- delete from core_live_obligations l using legacy_agent_waits_migrated m
--   where l.core = 'workflow' and l.project = m.project and l.kind = 'start' and l.subject = m.subject
--     and l.episode = m.episode;
-- update core_obligation_tables t set state = jsonb_set(t.state, '{Table,Entries}', coalesce((
--     select jsonb_agg(e) from jsonb_array_elements(coalesce(t.state->'Table'->'Entries', '[]'::jsonb)) e
--     where not exists (select 1 from legacy_agent_waits_migrated m where m.project = t.project
--       and e->'ID'->>'Kind' = 'start' and e->'ID'->>'Subject' = m.subject
--       and (e->'ID'->>'Episode')::bigint = m.episode)), 'null'::jsonb))
--   where t.core = 'workflow' and t.project in (select project from legacy_agent_waits_migrated);
-- update plan_tasks p set agent_wait_effect = 0 from legacy_agent_waits_migrated m
--   where p.issue = m.issue and p.generation = m.generation and p.task = m.task and p.agent_wait_effect = m.episode;
-- drop table legacy_agent_waits_migrated;
-- delete from schema_version where version = 20261218200127;
-- commit;
create table if not exists legacy_agent_waits_migrated (
  project text not null,
  issue text not null,
  generation bigint not null,
  task text not null,
  subject text not null,
  episode bigint not null check (episode > 0),
  primary key (issue, generation, task)
);

do $$
declare
  limit_runner constant bigint := 10000;
  limit_turn constant bigint := 60000;
  limit_start constant bigint := 3600000;
  limit_work_start constant bigint := 900000;
  budget constant bigint := limit_start + 2 * limit_turn + 5 * limit_runner;
  issue_key_pattern constant text := '^[A-Z][A-Z0-9]*-[0-9]+$';
  w record;
  current_issue record;
  parent_issue record;
  v_project_token text;
  v_owner_key text;
  v_owner_token text;
  v_seen text[];
  v_role_at text;
  v_place bigint;
  v_steps bigint;
  v_merges boolean;
  v_beside boolean;
  v_subject text;
  v_episode bigint;
  v_at bigint;
  v_work_point bigint;
  v_deadline bigint;
  v_controller_point bigint;
  v_outage_point bigint;
  v_last_effect bigint;
  v_point_name text;
  v_point_due bigint;
  v_entry jsonb;
  v_highest jsonb;
begin
  for w in
    select p.issue, p.generation, p.task, p.running_kind, p.position, i.tree, i.project
    from plan_tasks p join issues i on i.key = p.issue and i.generation = p.generation
    where p.state = 'running' and p.step_wait = 'agent' and p.agent_wait_effect = 0
    order by p.issue, p.task
  loop
    -- The core's place of the task and the role at it (line.go:30-46, :76-100; PlaceRole).
    select count(*) into v_steps from plan_steps s
      where s.issue = w.issue and s.generation = w.generation and s.task = w.task;
    v_place := 0;
    v_role_at := null;
    if w.running_kind = 'step' and w.position between 1 and v_steps then
      select case when s.agent_key = 'owner' then 'architect' else s.role end into v_role_at from plan_steps s
        where s.issue = w.issue and s.generation = w.generation and s.task = w.task and s.position = w.position;
      v_place := w.position;
    elsif w.running_kind = 'retro' then
      -- The task merges: its plan's one task no task needs, or, where the plan has not exactly one,
      -- any task at its retro (record.StoredPlan.MergingTask, plan.Sinks).
      with sinks as (
        select t.task from plan_tasks t
        where t.issue = w.issue and t.generation = w.generation
          and not exists (select 1 from plan_tasks o where o.issue = t.issue and o.generation = t.generation
            and t.task = any(o.needs)))
      select case when (select count(*) from sinks) = 1 then exists (select 1 from sinks where task = w.task) else true end
        into v_merges;
      v_beside := coalesce((select r.retro_beside_merge from run_retros r
        where r.issue = w.issue and r.generation = w.generation), false);
      if not v_merges or v_beside then
        -- A retro its line holds no place for: the release before writes no wait there
        -- (workflow/retro.go:428-452 gives the retro beside the merge with no wait), and the core
        -- holds none at place 0 (settle_inputs.go:113-116), so the deploy stops on such a row.
        raise exception 'legacy agent wait at a retro its line holds no place for: issue %, task %, generation %, place retro (the task merges: %, the run walks the retro beside the merge: %)',
          w.issue, w.task, w.generation, v_merges, v_beside;
      end if;
      v_role_at := 'implementer';
      v_place := v_steps + 1;
    end if;
    if v_place = 0 then
      -- B: no place of the task's line.
      update plan_tasks set step_wait = '', step_wait_since = null
        where issue = w.issue and generation = w.generation and task = w.task;
      continue;
    end if;

    -- A: the held start of the task's place.
    v_project_token := regexp_replace(lower(w.project), '[^a-z0-9]', '', 'g');
    v_subject := format('%s/%s/%s/%s/agent-wait', w.issue, w.task, v_place, v_role_at);

    -- The owning architect (OwningIssue with the store's HoldsRole).
    v_owner_key := null;
    if w.issue !~ issue_key_pattern then
      v_owner_key := w.tree;
    else
      select key, tree, parent into current_issue from issues where key = w.issue;
      v_seen := array[]::text[];
      loop
        if current_issue.key = current_issue.tree then
          v_owner_key := w.tree;
          exit;
        end if;
        if current_issue.key !~ issue_key_pattern or exists (
          select 1 from claims c
          where c.token = 'legion-' || v_project_token || '-' || lower(current_issue.key) || '-architect'
            and c.state not in ('failed', 'retired')
            and (c.state <> 'suspended' or c.suspended_by = 'released')) then
          v_owner_key := current_issue.key;
          exit;
        end if;
        v_seen := v_seen || current_issue.key;
        if current_issue.parent is null or current_issue.parent = any(v_seen) then
          v_owner_key := w.tree;
          exit;
        end if;
        select key, tree, parent into parent_issue from issues
          where key = current_issue.parent and tree = w.tree and key ~ issue_key_pattern;
        if not found then
          v_owner_key := w.tree;
          exit;
        end if;
        current_issue := parent_issue;
      end loop;
    end if;
    v_owner_token := '';
    if v_owner_key ~ issue_key_pattern then
      v_owner_token := 'legion-' || v_project_token || '-' || lower(v_owner_key) || '-architect';
    end if;

    -- The effect id: the subject's minted + 1, minted raised to e + 1.
    insert into core_subjects (core, subject, now, minted) values ('workflow', w.issue, 0, 0)
      on conflict (core, subject) do nothing;
    update core_subjects set minted = minted + 2 where core = 'workflow' and subject = w.issue
      returning minted - 1 into v_episode;

    -- The project's obligation table, created as LockComposition creates it.
    insert into core_obligation_tables (core, project, state)
      select 'workflow', w.project, jsonb_build_object('Table', jsonb_build_object('LastEffect',
        coalesce(max(substr(key, length('point:' || w.project || ':') + 1)::bigint), 0)))
      from core_events where core = 'workflow' and left(key, length('point:' || w.project || ':')) = 'point:' || w.project || ':'
        and substr(key, length('point:' || w.project || ':') + 1) ~ '^[0-9]+$'
      on conflict (core, project) do nothing;

    select greatest(t.now, coalesce(s.now, 0), (extract(epoch from clock_timestamp()) * 1000)::bigint),
           coalesce((t.state->'Table'->>'LastEffect')::bigint, 0)
      into v_at, v_last_effect
      from core_obligation_tables t left join core_subjects s on s.core = 'workflow' and s.subject = w.issue
      where t.core = 'workflow' and t.project = w.project
      for update of t;

    v_work_point := v_at + limit_work_start;
    v_deadline := v_work_point + budget;
    v_controller_point := v_deadline - (limit_start / 2 + limit_turn + 3 * limit_runner);
    v_outage_point := v_deadline - limit_runner;
    v_entry := jsonb_build_object(
      'ID', jsonb_build_object('Kind', 'start', 'Subject', v_subject, 'Episode', v_episode),
      'Owner', v_owner_token, 'Created', v_at, 'WorkPoint', v_work_point, 'ControllerPoint', v_controller_point,
      'OutagePoint', v_outage_point, 'Deadline', v_deadline, 'WorkDue', false, 'OwnerTold', false,
      'ControllerTold', false, 'Outage', 0);

    -- Highest of (start, the subject) raised to e, or appended where the table holds none.
    select coalesce(t.state->'Table'->'Highest', '[]'::jsonb) into v_highest
      from core_obligation_tables t where t.core = 'workflow' and t.project = w.project;
    if exists (select 1 from jsonb_array_elements(v_highest) h where h->>'Kind' = 'start' and h->>'Subject' = v_subject) then
      select jsonb_agg(case when h->>'Kind' = 'start' and h->>'Subject' = v_subject
        then jsonb_set(h, '{Episode}', to_jsonb(v_episode)) else h end)
        into v_highest from jsonb_array_elements(v_highest) h;
    else
      v_highest := v_highest || jsonb_build_array(jsonb_build_object('Kind', 'start', 'Subject', v_subject, 'Episode', v_episode));
    end if;

    update core_obligation_tables t set
      state = jsonb_set(jsonb_set(jsonb_set(t.state,
        '{Table,Entries}', coalesce(nullif(t.state->'Table'->'Entries', 'null'::jsonb), '[]'::jsonb) || jsonb_build_array(v_entry)),
        '{Table,Highest}', v_highest),
        '{Table,LastEffect}', to_jsonb(v_last_effect + 3)),
      now = v_at
      where t.core = 'workflow' and t.project = w.project;

    -- The three points, under the ids the table's ask_point effects take.
    foreach v_point_name in array array['work', 'controller', 'outage'] loop
      v_last_effect := v_last_effect + 1;
      v_point_due := case v_point_name when 'work' then v_work_point when 'controller' then v_controller_point else v_outage_point end;
      insert into outbox (kind, issue, payload, attempts, next_at, last_error)
        values ('core_point', w.issue, jsonb_build_object('core', 'workflow', 'project', w.project, 'id', v_last_effect,
          'due', v_point_due, 'obligation', jsonb_build_object('kind', 'start', 'subject', v_subject, 'episode', v_episode),
          'point', v_point_name), 0, to_timestamp(v_point_due / 1000.0), '');
    end loop;

    insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
      values ('workflow', w.project, w.issue, w.generation, 'start', v_subject, v_episode);
    update plan_tasks set agent_wait_effect = v_episode
      where issue = w.issue and generation = w.generation and task = w.task;
    insert into legacy_agent_waits_migrated (project, issue, generation, task, subject, episode)
      values (w.project, w.issue, w.generation, w.task, v_subject, v_episode);
  end loop;
end
$$;
