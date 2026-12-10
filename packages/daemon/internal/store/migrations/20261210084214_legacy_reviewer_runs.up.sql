-- 20261210084214_legacy_reviewer_runs.up.sql — the ended run of a reviewer's step that no start
-- recorded, for the review decision its phases row keeps.
--
-- A reader that takes a task's review decision from the reviewer's run alone reads the reviewer's
-- run of that task with the highest entry (record.Store.EntryRuns, an entry above 0), then the
-- phases row of that run's step (record.StepRowOf). This release's state reads the reviewer's row
-- now (record.RoleRowNow): the row of the step of the reviewer's run of the highest entry, and where
-- no run of the reviewer holds an entry as high as its phases rows do, the row of that highest
-- entry, so it serves such a decision from the row. This file gives the store's history the run, so
-- a reader with no such fallback finds the decision too. A review writes the decision only while
-- its task stands in reviewing, after the entry into reviewing that cleared the last one and started
-- the reviewer's step (workflow's review), and a new generation clears it too
-- (record.Store.ClearGeneration). So a decision on a row is of the issue's current generation and of
-- a reviewer's step started at it. The upgrade leaves that step with no run in two cases:
--   * its place holds no row: the step ran and ended before 20261117004117_step_starts, which wrote
--     no row for a run that was over, and the boot opens a run only for the step an issue stands in;
--   * its place's latest row is of an earlier generation and reads uncounted: the step ran under a
--     release that records no step, after a rollback below the release that records each step and
--     a re-admission there, and the roll forward (20261117064152_step_starts_roll_forward) marked
--     the place uncounted, whose run the boot opens only where the issue stands.
-- 20261207052831_step_runs stamped the reviewer's row with the step of the plan of one task it wrote,
-- and its fill gave that row's entry to no run (a run of an earlier generation takes 0). So no run
-- holds the entry of the decision the store keeps, and only the fallback to the phases row reads it.
--
-- This file writes that run, ended, at the issue's generation and the row's stamp, for each
-- reviewer's phases row that holds a decision (phases.decision) and an entry above 0, stamped with
-- a step of a task of its issue's plan at the issue's generation that the plan in force gives the
-- reviewer (step_run_role), where that task does not stand at that step, running or held, in a
-- tree whose root does not linger (record.Issue.Lingers): such a step's run is the boot's to open
-- (record.Store.OpenUncountedStep), which takes the same row's entry where the uncounted row is of
-- an earlier generation, while the boot's end rule holds the step of a lingering root's tree over
-- and opens no run of it (workflow's runOverByStanding), so this file writes that one ended.
--   * Its count is the one the boot's open gives such a run: 0 at a place that holds no run, so the
--     place's next start still counts 1; one past the uncounted row, so the place's next start
--     counts one more there, as after that open. Where it follows an uncounted row it marks that row
--     ended, as that open does, so the row keeps its key and its count, and its claim no longer reads
--     as working a step (record.RunsAStepOn).
--   * Its claim is the row's (phases.claim, the claim of the reviewer's last completion), else the
--     reviewer's own claim, on which a release before plan agents ran each reviewer
--     (record.StepRunClaim), spelled as 20261207052831_step_runs spells it.
--   * Its entry facts are the row's (record.RunEntry, the columns record's legacyRowEntry reads),
--     and its moment the row's entry_raised_at, when that entry was raised (workflow's
--     upgradedStart).
--   * Its plan, branch and role are a start's (record's insertRun).
-- It names no pull request, since the store keeps no fact of which one that reviewer read, and keeps
-- no record, since no step record of that run was ever written; every other column takes its
-- default. It changes no other row, moves no issue or task, starts no step and queues nothing. A
-- row with no decision or no entry, a row of no step or of a step the plan does not give the
-- reviewer, and a place whose latest run is of the issue's generation or does not read uncounted
-- get no run: the store names no run for them. The release before reads such a run as any ended
-- run.
--
-- There is no down file: the way back is the transaction that ends this header (migrations.WayBack),
-- run with every project's daemon on the database stopped, through
-- psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1. Run it first in
-- docs/rollbacks/20261207052831_step_runs.md#release-rollback-order, before
-- 20261209072212_children_wait_owner, 20261208231848_step_run_waits, 20261207052831_step_runs
-- and the rest of this release, then the older main releases including 20261208143936_step_commits.
-- Run each way back only where recorded and absent from the target release. It deletes this
-- migration's version row alone and runs again with no error. It keeps every run this file wrote, and the ended
-- mark it gave each uncounted row it followed: nothing marks such a run as this file's, since an
-- earlier release left ended runs with no record too, and the release before reads both as ended
-- runs of their place, so its state serves the decision too. The roll forward finds each such
-- place's latest run ended, so it writes no run twice. A rollback below 20261207052831_step_runs
-- folds each place to its latest run, which keeps such a run and drops the row below it, and copies
-- the run's entry facts back onto the row they came from, writing entry_given_entry and
-- entry_given_generation from the run where the row holds a given task, as it does for each run.
--
-- begin;
-- delete from schema_version where version = 20261210084214;
-- commit;
with legacy as (
  select p.issue, i.generation, t.task, p.step_place as place, coalesce(latest.starts + 1, 0) as starts,
    coalesce(nullif(p.claim, ''), 'legion-' || regexp_replace(lower(i.project), '[^a-z0-9]', '', 'g') || '-'
      || lower(split_part(i.key, '-', 1)) || '-' || split_part(i.key, '-', 2) || '-reviewer') as claim,
    p.entry_raised_at, p.entry, p.entry_task, p.entry_given_task, coalesce(p.entry_from, '') as entry_from, p.entry_moved_back,
    coalesce(given.artifact_id, '') as plan_artifact, coalesce(given.version, 0) as plan_version,
    coalesce(nullif(t.branch, ''), 'legion/' || i.key) as branch,
    latest.generation as uncounted_generation, latest.starts as uncounted_starts
  from phases p
  join issues i on i.key = p.issue
  join plan_tasks t on t.issue = i.key and t.generation = i.generation and t.task = p.step_task
  left join lateral (select plan.artifact_id, plan.version from issue_plans plan
      where plan.issue = i.key and plan.generation = i.generation order by plan.version desc limit 1) given on true
  left join lateral (select s.generation, s.starts, s.run from step_starts s
      where s.issue = p.issue and s.task = t.task and s.kind = 'step' and s.place = p.step_place
      order by s.starts desc, s.generation desc limit 1) latest on true
  where p.role = 'reviewer' and p.decision is not null and p.entry > 0 and p.step_place >= 1
    and step_run_role(i.key, i.generation, t.task, 'step', p.step_place) = 'reviewer'
    and not (t.state in ('running', 'held') and t.running_kind = 'step' and t.position = p.step_place
      and not exists (select 1 from issues root where root.key = i.tree and root.linger_until is not null))
    and (latest.starts is null or latest.run = 'uncounted' and latest.generation < i.generation
      and not exists (select 1 from step_starts s where s.issue = p.issue and s.task = t.task and s.kind = 'step'
        and s.place = p.step_place and s.generation = i.generation))
), superseded as (
  update step_starts s set run = 'ended'
  from legacy l
  where l.uncounted_starts is not null and s.issue = l.issue and s.generation = l.uncounted_generation and s.task = l.task
    and s.kind = 'step' and s.place = l.place and s.starts = l.uncounted_starts
)
insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task, given_task,
  entry_from, entry_moved_back, plan_artifact, plan_version, branch, role)
select issue, generation, task, 'step', place, starts, claim, entry_raised_at, 'ended', entry, entry_task, entry_given_task,
  entry_from, entry_moved_back, plan_artifact, plan_version, branch, 'reviewer'
from legacy;
