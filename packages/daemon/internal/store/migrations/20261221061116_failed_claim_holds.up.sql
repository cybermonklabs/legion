-- 20261221061116_failed_claim_holds.up.sql — every task an earlier release held for its worker's
-- failed claim, or held escalated, released where it stands, with its issue, at the deploy.
--
-- The release before held the task of a phase worker whose claim failed (plan_tasks.state 'held',
-- hold_reason '': workflow's claimFailed, main 689380f4 workflow/engine_claim_failure.go:242-280)
-- until its architect's retry_or_escalate retried it or escalated it (hold_reason 'escalated':
-- workflow's escalateHold), and a person's todo on a held root retried it too. This release holds
-- no task for a failed claim (R42: only a gone role or model refuses a start) and has none of
-- those releases, so a task left held so would never move again. This migration writes each such
-- task as record.Store.ReleaseTask wrote the end of a hold: running at the place it stands, or
-- waiting at no act where it stands at none (running_kind ''), with no hold reason and no unknown
-- origin of its hold. The hold kept the step's run open (claimFailed and escalateHold end no run),
-- so a task released at a step carries the open run of that step, which the workflow core's loader
-- reads (the copy's IdleCarried by OpenRunAt); a step that holds no counted run gets one at the
-- boot (workflow's OpenUncountedRuns). It writes no start, no obligation and no notice.
--
-- Each issue that stood held with such a task of its current generation, or whose copy names such a
-- hold (issues.phase 'held', hold_reason null, '' or 'escalated'), has its copy (issues.phase,
-- held_from, hold_reason) written where its tasks now put it, as workflow's derivedStanding reads
-- them, frozen here: where a task of the generation runs, at the phase of the running task first by
-- its phase's rank in today's order (planning, implementing, testing, reviewing, accepting, retro,
-- merging; a step of a role the deployment defines ranked as implementing) and then by task id, the
-- phase of a task being retro or merging at its retro or merge and, at a step, the phase its plan
-- step's role runs as (planner planning, implementer implementing, tester testing, reviewer
-- reviewing, acceptance or the owner's architect accepting, any other role step: plan.RunsAs and
-- pods.RunPhase); where none runs and a task is stopped or still held for another reason, held
-- from the phase of the first such task by that order, for its stop ('task-stopped') or for the
-- reason its row holds; and otherwise at admitted with no hold. An issue whose copy names a stop or
-- another kept reason and none of whose tasks runs keeps its copy. An issue with no plan rows of
-- its generation stands at the phase its copy's hold came from
-- (admitted where the copy names none). A hold changes no status, so issues.status already names
-- the status of the phase the issue goes back to. issue_holds keeps its row, which no issue that is
-- not held reads.
--
-- It is a snapshot: it restates, frozen at this migration, the rule of the Go it ships with, and
-- depends on no application code that changes later.
--
-- Way back, with every daemon sharing this database stopped: the release before reads a task
-- running at its step as running, and an issue at a phase as standing there, so it needs no row
-- back; the holds this migration ended are not restored, and that release starts nothing for such
-- a task until its worker's next start, as for a task its worker
-- failed on before the hold. The delete of this migration's row lets the roll forward release again
-- every hold the release before wrote meanwhile.
--
-- begin;
-- delete from schema_version where version = 20261221061116;
-- commit;
create temporary table failed_claim_released (issue text primary key) on commit drop;

insert into failed_claim_released (issue)
  select t.issue from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
   where t.state = 'held' and t.hold_reason in ('', 'escalated')
  union
  select i.key from issues i where i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated');

update plan_tasks set state = case when running_kind = '' then 'waiting' else 'running' end,
    hold_reason = '', hold_origin_unknown = false
  where state = 'held' and hold_reason in ('', 'escalated');

with task_phases as (
  select t.issue, t.task, t.state, case t.state when 'stopped' then 'task-stopped' else t.hold_reason end as reason,
    case t.running_kind
      when 'retro' then 'retro'
      when 'merge' then 'merging'
      when 'step' then coalesce((select case s.role
          when 'planner' then 'planning' when 'implementer' then 'implementing' when 'tester' then 'testing'
          when 'reviewer' then 'reviewing' when 'acceptance' then 'accepting' when 'architect' then 'accepting'
          else 'step' end
        from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task
          and s.position = t.position), 'step')
      else 'admitted' end as at
  from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
  where t.issue in (select issue from failed_claim_released)
), ranked as (
  select p.*, coalesce(array_position(array['planning', 'implementing', 'testing', 'reviewing', 'accepting', 'retro', 'merging']::text[],
    case when p.at = 'step' then 'implementing' else p.at end), 0) as rank
  from task_phases p
), standing as (
  select r.issue,
    (select at from ranked where ranked.issue = r.issue and ranked.state = 'running' order by rank, task collate "C" limit 1) as running,
    (select at from ranked where ranked.issue = r.issue and ranked.state in ('stopped', 'held') order by rank, task collate "C" limit 1) as holding,
    (select reason from ranked where ranked.issue = r.issue and ranked.state in ('stopped', 'held') order by rank, task collate "C" limit 1) as holding_reason,
    exists (select 1 from issue_plans p join issues i on i.key = p.issue and i.generation = p.generation where p.issue = r.issue) as planned
  from failed_claim_released r
)
update issues i set
    phase = case
      when s.running is not null then s.running
      when not s.planned then coalesce(i.held_from, 'admitted')
      when s.holding is not null then 'held'
      else 'admitted' end,
    held_from = case when s.running is null and s.planned then s.holding end,
    hold_reason = case when s.running is null and s.planned and s.holding is not null then nullif(s.holding_reason, '') end
  from standing s
  where i.key = s.issue and i.phase = 'held'
    and (s.running is not null or coalesce(i.hold_reason, '') in ('', 'escalated'));

