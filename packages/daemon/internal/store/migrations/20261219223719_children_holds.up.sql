-- 20261219223719_children_holds.up.sql — the holds open children kept on their parents' work, released.
--
-- This release holds no start, retro or sign-off for open Dispatch children: only a parent's close
-- waits for them. Each task of an issue's current generation that the release before held for its
-- children (plan_tasks.state 'held', hold_reason 'children') runs again at its place, and the task
-- whose start the issue's wait on its children held (issues.children_wait_start, its owner
-- children_wait_owner) keeps that start as the task's own: its text, reason, re-admission and
-- pull-request selection move to plan_tasks.start_*. A released task at a step or a retro waits
-- for its agent, and is given the start obligation, live projection and three point rows the
-- workflow core keeps for such a wait, as 20261218200127_legacy_agent_waits writes them, so the
-- core owes its start at the next fact. The issue stands at the phase its first running task's
-- place gives, no longer held or awaiting its children. A task held for its children at its merge
-- (running_kind 'merge') stays as it is: the daemon's boot converts it through the core's ordinary
-- merger start (workflow's convertLegacyMerges), and a row the core declines stays held, its
-- hold_reason 'children', until a later boot converts it. An issue in backlog or any other status
-- outside the workflow is released to its place and waits for no agent: nothing starts it.
--
-- It deletes the outbox rows no daemon of this release runs: phase_ended, the supervise retire_task,
-- the children-first, awaiting-children and retro-held notices and the awaiting_children role
-- message; then drops children_first_notices and the columns of the issue's wait on its children.
--
-- Way back, with every daemon sharing this database stopped. It adds the columns and the table
-- back, empty, and the release before reads every released task as the running task it is. It
-- can run again: each statement leaves a shape it already finds as it is.
--
-- begin;
-- alter table issues add column if not exists children_wait_start text check (children_wait_start <> ''),
--   add column if not exists children_wait_task text check (children_wait_task <> ''),
--   add column if not exists children_wait_reason text check (children_wait_reason <> ''),
--   add column if not exists children_wait_since timestamptz, add column if not exists children_wait_children text[],
--   add column if not exists children_waited_at timestamptz,
--   add column if not exists children_wait_owner text check (children_wait_owner <> ''),
--   add column if not exists children_wait_readmission jsonb,
--   add column if not exists children_wait_pull_known boolean not null default false,
--   add column if not exists children_wait_pull_repo text not null default '',
--   add column if not exists children_wait_pull_number integer not null default 0;
-- alter table issues drop constraint if exists issues_children_wait_shape,
--   add constraint issues_children_wait_shape check (
--     (children_wait_task is null) = (children_wait_start is null)
--     and (children_wait_reason is null) = (children_wait_start is null)
--     and (children_wait_since is null) = (children_wait_start is null)
--     and (children_wait_owner is null) = (children_wait_start is null)
--     and (children_wait_start is not null or children_wait_children is null)
--     and (phase <> 'awaiting_children' or children_wait_start is not null and held_from is null));
-- alter table issues drop constraint if exists issues_children_wait_pull_shape,
--   add constraint issues_children_wait_pull_shape check (
--     (children_wait_pull_repo = '' and children_wait_pull_number = 0)
--     or (children_wait_pull_known and children_wait_pull_repo <> '' and children_wait_pull_number > 0));
-- create table if not exists children_first_notices (
--   issue text not null references issues (key) on delete cascade,
--   tree text not null,
--   generation bigint not null check (generation >= 0),
--   told_at timestamptz not null,
--   primary key (issue, tree, generation));
-- delete from schema_version where version = 20261219223719;
-- commit;

alter table issues drop constraint issues_children_wait_shape;

create temporary table children_hold_release on commit drop as
select i.key as issue, i.project, i.tree, i.generation, i.status, i.phase as issue_phase,
       t.task, t.state, t.running_kind, t.position, t.step_wait, t.agent_wait_effect,
       (i.children_wait_start is not null and i.children_wait_owner = t.task) as child_wait,
       i.children_wait_task, i.children_wait_reason, i.children_wait_since, i.children_wait_readmission,
       i.children_wait_pull_known, i.children_wait_pull_repo, i.children_wait_pull_number
from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
where ((t.state = 'held' and t.hold_reason = 'children')
   or (i.children_wait_start is not null and i.children_wait_owner = t.task))
  and t.running_kind <> 'merge';

update plan_tasks t set
  state = case when r.state = 'held' then 'running' else t.state end,
  hold_reason = case when r.state = 'held' then '' else t.hold_reason end,
  step_wait = case when r.step_wait = '' and r.running_kind in ('step', 'retro')
                   and r.status not in ('triage', 'backlog', 'icebox', 'done') then 'agent' else t.step_wait end,
  step_wait_since = case when r.step_wait = '' and r.running_kind in ('step', 'retro')
                   and r.status not in ('triage', 'backlog', 'icebox', 'done') then coalesce(r.children_wait_since, now()) else t.step_wait_since end,
  start_task = case when r.child_wait then r.children_wait_task else t.start_task end,
  start_reason = case when r.child_wait then r.children_wait_reason else t.start_reason end,
  start_readmission = case when r.child_wait then r.children_wait_readmission else t.start_readmission end,
  start_pull_known = case when r.child_wait then r.children_wait_pull_known else t.start_pull_known end,
  start_pull_repo = case when r.child_wait then r.children_wait_pull_repo else t.start_pull_repo end,
  start_pull_number = case when r.child_wait then r.children_wait_pull_number else t.start_pull_number end
from children_hold_release r
where t.issue = r.issue and t.generation = r.generation and t.task = r.task;

-- The issue's own phase follows its running tasks, ordered as the workflow orders their phases.
with phases as (
  select t.issue, t.task, case t.running_kind
    when 'retro' then 'retro' when 'merge' then 'merging'
    when 'step' then coalesce((select case s.role
      when 'planner' then 'planning' when 'implementer' then 'implementing'
      when 'tester' then 'testing' when 'reviewer' then 'reviewing'
      when 'architect' then 'accepting' else 'step' end
      from plan_steps s where s.issue = t.issue and s.generation = t.generation
        and s.task = t.task and s.position = t.position), 'admitted')
    else 'admitted' end as at
  from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
  where t.state = 'running' and t.issue in (select issue from children_hold_release)
), first_phase as (
  select distinct on (issue) issue, at from phases
  order by issue, coalesce(array_position(array['planning','implementing','testing','reviewing','accepting','retro','merging'],
    case when at = 'step' then 'implementing' else at end), 0), task
)
update issues i set phase = p.at, held_from = null, hold_reason = null
from first_phase p where i.key = p.issue;

do $$
declare
  w record;
  current_issue record;
  parent_issue record;
  v_project_token text;
  v_owner_key text;
  v_owner_token text;
  v_seen text[];
  v_role text;
  v_place bigint;
  v_steps bigint;
  v_merges boolean;
  v_beside boolean;
  v_subject text;
  v_episode bigint;
  v_at bigint;
  v_work_point bigint;
  v_alert_point bigint;
  v_outage_point bigint;
  v_deadline bigint;
  v_last_effect bigint;
  v_point text;
  v_due bigint;
  v_entry jsonb;
  v_highest jsonb;
begin
  for w in
    select r.* from children_hold_release r join plan_tasks t
      on t.issue = r.issue and t.generation = r.generation and t.task = r.task
    where r.step_wait = '' and t.step_wait = 'agent' and t.agent_wait_effect = 0
    order by r.issue, r.task
  loop
    select count(*) into v_steps from plan_steps s
      where s.issue = w.issue and s.generation = w.generation and s.task = w.task;
    v_place := 0;
    v_role := null;
    if w.running_kind = 'step' and w.position between 1 and v_steps then
      select case when s.agent_key = 'owner' then 'architect' else s.role end into v_role
      from plan_steps s where s.issue = w.issue and s.generation = w.generation
        and s.task = w.task and s.position = w.position;
      v_place := w.position;
    elsif w.running_kind = 'retro' then
      with sinks as (
        select t.task from plan_tasks t where t.issue = w.issue and t.generation = w.generation
          and not exists (select 1 from plan_tasks o where o.issue = t.issue and o.generation = t.generation
            and t.task = any(o.needs)))
      select case when (select count(*) from sinks) = 1 then exists (select 1 from sinks where task = w.task) else true end
        into v_merges;
      v_beside := coalesce((select r.retro_beside_merge from run_retros r
        where r.issue = w.issue and r.generation = w.generation), false);
      if v_merges and not v_beside then
        v_role := 'implementer';
        v_place := v_steps + 1;
      end if;
    end if;
    if v_place = 0 then
      update plan_tasks set step_wait = '', step_wait_since = null
        where issue = w.issue and generation = w.generation and task = w.task;
      continue;
    end if;

    v_project_token := regexp_replace(lower(w.project), '[^a-z0-9]', '', 'g');
    v_subject := format('%s/%s/%s/%s/agent-wait', w.issue, w.task, v_place, v_role);
    v_owner_key := null;
    if w.issue !~ '^[A-Z][A-Z0-9]*-[0-9]+$' then
      v_owner_key := w.tree;
    else
      select key, tree, parent into current_issue from issues where key = w.issue;
      v_seen := array[]::text[];
      loop
        if current_issue.key = current_issue.tree then
          v_owner_key := w.tree;
          exit;
        end if;
        if current_issue.key !~ '^[A-Z][A-Z0-9]*-[0-9]+$' or exists (
          select 1 from claims c where c.token = 'legion-' || v_project_token || '-' || lower(current_issue.key) || '-architect'
            and c.state not in ('failed', 'retired') and (c.state <> 'suspended' or c.suspended_by = 'released')) then
          v_owner_key := current_issue.key;
          exit;
        end if;
        v_seen := v_seen || current_issue.key;
        if current_issue.parent is null or current_issue.parent = any(v_seen) then
          v_owner_key := w.tree;
          exit;
        end if;
        select key, tree, parent into parent_issue from issues
          where key = current_issue.parent and tree = w.tree and key ~ '^[A-Z][A-Z0-9]*-[0-9]+$';
        if not found then
          v_owner_key := w.tree;
          exit;
        end if;
        current_issue := parent_issue;
      end loop;
    end if;
    v_owner_token := '';
    if v_owner_key ~ '^[A-Z][A-Z0-9]*-[0-9]+$' then
      v_owner_token := 'legion-' || v_project_token || '-' || lower(v_owner_key) || '-architect';
    end if;
    insert into core_subjects (core, subject, now, minted) values ('workflow', w.issue, 0, 0)
      on conflict (core, subject) do nothing;
    update core_subjects set minted = minted + 2 where core = 'workflow' and subject = w.issue
      returning minted - 1 into v_episode;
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
      where t.core = 'workflow' and t.project = w.project for update of t;
    v_work_point := v_at + 900000;
    v_deadline := v_work_point + 1900000;
    v_alert_point := v_deadline - 20000;
    v_outage_point := v_deadline - 10000;
    v_entry := jsonb_build_object(
      'ID', jsonb_build_object('Kind', 'start', 'Subject', v_subject, 'Episode', v_episode),
      'Owner', v_owner_token, 'Created', v_at, 'WorkPoint', v_work_point, 'AlertPoint', v_alert_point,
      'OutagePoint', v_outage_point, 'Deadline', v_deadline, 'WorkDue', false, 'OwnerTold', false,
      'Alerted', false, 'Outage', 0);
    select coalesce(t.state->'Table'->'Highest', '[]'::jsonb) into v_highest
      from core_obligation_tables t where t.core = 'workflow' and t.project = w.project;
    if exists (select 1 from jsonb_array_elements(v_highest) h where h->>'Kind' = 'start' and h->>'Subject' = v_subject) then
      select jsonb_agg(case when h->>'Kind' = 'start' and h->>'Subject' = v_subject
        then jsonb_set(h, '{Episode}', to_jsonb(v_episode)) else h end)
        into v_highest from jsonb_array_elements(v_highest) h;
    else
      v_highest := v_highest || jsonb_build_array(jsonb_build_object('Kind', 'start', 'Subject', v_subject, 'Episode', v_episode));
    end if;
    update core_obligation_tables t set state = jsonb_set(jsonb_set(jsonb_set(t.state,
      '{Table,Entries}', coalesce(nullif(t.state->'Table'->'Entries', 'null'::jsonb), '[]'::jsonb) || jsonb_build_array(v_entry)),
      '{Table,Highest}', v_highest), '{Table,LastEffect}', to_jsonb(v_last_effect + 3)), now = v_at
      where t.core = 'workflow' and t.project = w.project;
    foreach v_point in array array['work', 'alert', 'outage'] loop
      v_last_effect := v_last_effect + 1;
      v_due := case v_point when 'work' then v_work_point when 'alert' then v_alert_point else v_outage_point end;
      insert into outbox (kind, issue, payload, attempts, next_at, last_error)
        values ('core_point', w.issue, jsonb_build_object('core', 'workflow', 'project', w.project, 'id', v_last_effect,
          'due', v_due, 'obligation', jsonb_build_object('kind', 'start', 'subject', v_subject, 'episode', v_episode),
          'point', v_point), 0, to_timestamp(v_due / 1000.0), '');
    end loop;
    insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
      values ('workflow', w.project, w.issue, w.generation, 'start', v_subject, v_episode);
    update plan_tasks set agent_wait_effect = v_episode
      where issue = w.issue and generation = w.generation and task = w.task;
  end loop;
end $$;

delete from outbox where kind = 'phase_ended';
delete from outbox where kind = 'supervise' and payload->>'op' = 'retire_task';
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('children-first', 'awaiting-children', 'retro-held');
delete from outbox where kind = 'role_message'
  and starts_with(payload->>'body', issue || ': the issue moved into awaiting_children, where it waits on its open Dispatch children.');
drop table children_first_notices;
alter table issues drop constraint issues_children_wait_pull_shape,
  drop column children_wait_start, drop column children_wait_task, drop column children_wait_reason,
  drop column children_wait_since, drop column children_wait_children, drop column children_waited_at,
  drop column children_wait_owner, drop column children_wait_readmission,
  drop column children_wait_pull_known, drop column children_wait_pull_repo, drop column children_wait_pull_number;
