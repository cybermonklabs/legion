-- 20261207052831_step_runs.up.sql — one row of step_starts for each run of a step.
--
-- step_starts held one row for each place of a task where a step runs (issue, task, kind, place),
-- which each start wrote again: the count of starts, the agent, the moment, the mark and the kept
-- record of the place's latest run. It now holds one row for each run, keyed (issue, generation,
-- task, kind, place, starts). starts keeps its name and its meaning: the place's count of starts
-- at the start that began the run, which only rises, across a re-admission too
-- (record.Store.ClearGeneration keeps every row), so it names one run of its place already. Every
-- step record's id (workflow.StepID, a uuid of the issue, the generation, the place and starts)
-- and every queued owner-step notice (record.NoticeStep: the place and starts) names the same run
-- after this file as before it. A start inserts the run at the place's next count, the highest
-- starts of the place plus one, with every column in one insert (record.Store.StartRun), under the
-- lock every fact applies under, and the key refuses a second insert of one count where two starts
-- of one place race. One open run for each place: the unique index step_starts_open_run holds
-- it, so the end of a run (record.Store.EndRun) and every read of the open run of a place
-- (record.Store.OpenRuns) find one. An uncounted row is over: the daemon's boot marks it ended and
-- inserts the open run that stands for it at the next count (record.Store.OpenUncountedStep), in
-- one transaction.
--
-- The row holds the run's issue, its generation, the document and the version of the plan in force
-- at its generation (plan_artifact and plan_version, issue_plans at the run's generation, '' and 0
-- for the project's default steps), the task, the step (kind and place), the role its step runs as,
-- the claim that runs it, its branch and its pull request. It holds no tree. agent already held a
-- claim token, so it is renamed claim, and the check step_starts_claim_check refuses an empty one:
-- every start writes its full claim in the statement that inserts the run. A merge that GitHub
-- made before any merger started writes no run (workflow's startNamedStep), since no agent ran it;
-- the pull request's merged state records it. The branch is the task's (plan_tasks.branch), else
-- the issue's (claim.IssueBranch). pull_requests is keyed by repository and number
-- (20261204192929_pull_requests_by_repository_and_number); the fill selects the branch's own
-- pull request in the issue's repository. pr_repo and pr_number are null until
-- that pull request is read, and a start, and each write of that pull request
-- (record.Store.PutPullRequest), write them on the open runs of (issue, branch) at the issue's
-- generation.
--
-- Each run stores the entry its start raised (workflow's enter): entry, the number, which stays
-- one count for each issue and role, one above the highest the role held; entry_task, the text
-- sent; given_task, the task composed, or the one a retry of the entry gave; entry_from, the phase
-- the start moved the issue from; and entry_moved_back, whether that move was a move back
-- (record.RunEntry). A start that raised no entry (the owner's acceptance, a promotion's start of a
-- step whose worker it does not start, a retro opened after a close) stores 0 and empty texts. A
-- phase worker's entry is its run's: every reader of it reads the run, and no write of this
-- release changes the entry columns of a worker's phases row, which keep what the release before
-- wrote there, and which the raise reads only where the role's runs hold no entry above them. The
-- architect runs no step, and its entry stays on its phases row.
--
-- Each run stores the role its step runs as, role, which its start writes in the statement that
-- inserts the run, from the plan rows in force at that start, and which no write changes after
-- (record.Store.StartRun, record.Run.Role): the merger at a merge, the implementer at a retro, and
-- at a step the issue's own architect where the plan step at the run's task and place, at its
-- generation, names the key owner (the owner's acceptance, record.OwnerClaim), else the role that
-- plan step names, and on the task default of a generation with no plan rows the role of its place
-- on today's line (record.TodaysSteps); '' for a step no plan step names. The function
-- step_run_role is the one statement of that rule, the rule record.PlaceRole states for a place:
-- the start calls it, and so does the fill below. So a run keeps the role it ran as when a later
-- version of the plan puts another role at its place or takes its step off the task's line, and
-- every reader of the role of a run reads the run's own (pods.RunRoleSQL), the phase a completion
-- is of among them (record.Store.RunPhase): the claim cannot give it, since the agent of a key on a
-- step of one role can run a step of another, and the plan rows give only the version in force.
--
-- The fill. Every row the table holds is the latest run of its place, since the release before
-- kept no other; the earlier runs are in Dispatch's step records alone. Each row keeps its count,
-- its mark, its moment, its kept record and its told marks. Its generation is the one its kept
-- record names, else its issue's. Its role is the one step_run_role gives it from the plan rows in
-- force at the upgrade, which this file writes first for an issue with none (below): the merger's
-- for a merge, the implementer's for a retro, the issue's own architect's for the owner's
-- acceptance, else the role of the plan step at its place, or on the task default of an earlier
-- generation with no plan rows the role of its place on today's line; and '' where no plan step
-- names its step, as for a step a later version took off its task's line, whose role no row holds
-- now. Its claim is the agent it holds, and where that is '' (a merge GitHub had made, which the
-- release before started with no agent, and the run its boot opened for such a merge), the claim
-- of that role, built as claim.NewToken builds it, from issues.project as claim.ProjectToken spells
-- it and the issue key in lower case. A row whose claim none of these gives, one of no issue or of
-- no step, stops the migration at the column's not-null rule, which names the row, rather than take
-- a claim it cannot tell. A run of the issue's current generation takes the entry of the phases
-- row that stands for its step: the row of its step (the role that works it, at its task and
-- place), else that role's row of no step, from which the release before read the step's entry
-- until the step's own row stood (record.StepRowOf); every other run takes 0. Its plan
-- is the version in force at its generation, its branch the task's or the issue's, and a run of
-- the issue's current generation names the pull request of its branch where one is stored.
--
-- A run with no plan rows gets a plan of one task. Each issue with a step_starts row of its current
-- generation, a phases row its current generation handed work (phases.entry_given_generation), or a
-- working phase (any phase other than admitted, awaiting_person, verifying and done), and no plan
-- rows at that generation gets version 0 of the source default, with no document and
-- no giver, and one task, default, whose block names no step, with the steps such a run walks:
-- today's line, phase.Order, which is the built-in default_steps (planner, implementer, tester,
-- reviewer, acceptance of the key owner), each named for its role and the acceptance named for
-- nobody, as record.NameAgents names them. A project's own default_steps is not read: a migration
-- reads no configuration, and the issue walks today's line already. The task stands where the issue
-- stands (record.PlacedAt, and PlaceOn on today's line, as record.RunningOf reads a run with no plan
-- rows): at the step of that phase, its retro or its merge; at the step whose start its wait on its
-- children holds; at its merge, done, in verifying; done, or left where its status is not done, in
-- done; and waiting at no act otherwise. Its state follows the issue's hold: held, with the hold's
-- reason where the task takes it (escalated, children), for an issue held, and stopped for one held
-- for a stopped task. Its branch is the issue's, which plan_branches records as given to the one
-- task of a plan of one. Its counts of returns are the implementer's phases row's, where a run with
-- no plan rows kept them (record.ImplementerCounts). Its run walks today's line, so the line its row
-- of run_retros records is set to the retro before the merge (retro_beside_merge false), the line a
-- run with no plan rows walks. Each phases row of no step of such an issue is stamped with the task
-- default and the place of its role on that line: the planner 1, the tester 3, the reviewer 4, the
-- merger 0, and the implementer 2, or 0, its retro, where the issue stands in its retro or past it
-- (merging, verifying, done after a merge), since its one row is then the retro's
-- (record.RoleRowAt). The architect's row runs no step and keeps none.
--
-- plan_tasks.legacy_phase_counts records the reset rule of a converted no-plan generation.
-- It defaults false. Only the conversion insert sets it true, where stands is neither admitted
-- nor awaiting_person. A hold from admitted resumes admitted and would take a native default
-- plan at its first step. A hold with no known origin still stands at held, not admitted.
-- Started no-plan generations never take plan rows in the release before, so their rounds,
-- conflict_rounds, backward_moves and cap_told reset on every tree return. ClearTreeGeneration
-- keeps that rule on their current task rows, excluding the root, without changing pass.
-- Native owner and default plans keep their counts. A new generation starts with false.
-- Only the conversion insert writes this provenance. Tree returns do not change it.
--
-- The way back drops legacy_phase_counts. Retained converted plans then follow the native rule,
-- as the release before reads them as native defaults. The roll forward adds the column false
-- and does not reclassify those existing plans. This loses their phases-owned reset rule for
-- the rest of that generation, but not their counts. A no-plan generation created during the
-- rollback window, or restored by the unknown-hold way back, is classified when converted again.
--
-- No second copy of the plan's task tree, and no start held on a task. plan_tasks.part_of,
-- owner_role and parent_ref, the part, the owner's role and the `parent` of each task's block,
-- go: the plan document is their one source, which register_plan reads at the version in force
-- before a later version's fact (intake.PlanGiven.Held), and the workflow compares the later
-- version with what it read (workflow's heldPlan). plan_tasks.children_wait_start,
-- children_wait_task, children_wait_reason and children_wait_readmission, the start of one task of
-- a plan of several that its issue's open Dispatch children held (20261204000100_task_held,
-- 20261205212853_claim_launch_failure_times), go with their checks: every wait is the issue's
-- (issues.children_wait_start and the columns beside it, which stay), as a plan of one task kept
-- it. register_plan takes plans of one task (plan.Supported), whose task names no owner, is part
-- of no task and never held a start of its own, so no row holds any of these but a parent. A task
-- that holds a start of its own stops the migration, naming the row, before any column is
-- dropped: with the release before running, let its issue's open children finish, so the return
-- sends that start, or take the issue out of the workflow with a person's Dispatch status, such
-- as backlog, which its project's daemon writes done; either clears the task's start, and the
-- upgrade then runs again.
--
-- The issue's own state. issues.issue_state holds the state of its own an issue was last moved
-- into that no task row and no Dispatch fact holds (record.Issue.OwnState): admitted, at a
-- generation whose tasks have not started or that has no plan rows; verifying, while its merged
-- work's close waits over its done tasks; done, where it left the workflow or was parked at a
-- generation no task of which runs; and '' for none. The daemon computes an issue's phase and hold
-- from its plan rows, this state, its wait on a person and its wait on its children (workflow's
-- derivedStanding), never from issues.phase, so a generation with no plan rows and no state of its
-- own stands at admitted; issues.phase, held_from and hold_reason are the copy of that answer for
-- Dispatch's status and Dispatch's API, which only its one writer writes (workflow's putStanding,
-- through record.Store.PutStanding). The fill takes each issue's own state from the phase it stands
-- in: admitted, verifying and done are their own, and every other phase is ''. The check
-- issues_issue_state_check holds the column to those four values.
--
-- A hold of no known origin. The release before kept some holds with no phase for them
-- (issues.phase held, held_from null) and read such an issue at held itself (record.StandsAt): its
-- slot, its notices and every reader of where it stands took the rule of held. No task row says
-- that: the plan of one task the fill writes for it stands at no act, held, as the task of an issue
-- held from admitted does. plan_tasks.hold_origin_unknown keeps the fact on the task
-- (record.PlanTask.HoldOriginUnknown): true for a held or stopped task at no act whose hold came
-- from no phase the record knows, false for every other task, so a task held from admitted keeps
-- its known origin. Such a task stands held from no phase (record.TaskStanding), and its issue at
-- held, never at admitted, the phase its place derives. The fill sets it, once every plan of one
-- task above is written, on each held or stopped task at no act, its hold not for its children, of
-- an issue that stands held with no phase for its hold at the task's generation: the default task
-- the fill wrote for such an issue, on a first upgrade and on a roll forward after the way back,
-- which gives such an issue back the record the release before held of it, a hold of no phase with
-- no plan rows, so the fill writes its plan again, stopped where its copy names task-stopped and
-- held otherwise. The check plan_tasks_hold_origin_unknown_check holds it to a held or stopped
-- task at no act whose hold is not for its children, which stands at a retro or a merge. A new
-- reason of the hold and a stop keep it, the end of the hold ends it (record.Store.ReleaseTask,
-- MoveTask), and a carry of the run copies it (record.Store.CarryPlan).
--
-- The copy of such a hold names no phase: its one writer writes held_from null
-- (record.Store.PutStanding) with the hold's reason beside it, escalated or task-stopped, which the
-- trigger issues_hold_reason_follows_hold of 0020_hold_reason_and_controller_notice cleared on every
-- row with no held_from. Its body now clears the reason of every row that does not stand in held,
-- the end of a hold, which is the same rule on every row a hold of a known phase writes.
--
-- The release before names each column of step_starts it reads and writes and writes one row for
-- each place with an upsert on (issue, task, kind, place), so a daemon of it fails each start on
-- this table until the way back runs: every daemon of the database moves past this migration
-- together, in either direction. It names the seven columns of plan_tasks this file drops in every
-- statement on that table (its record's PutPlan, CarryPlan, planTaskColumns, SetHeldStart,
-- MoveTask and StopTask), so it fails each read and write of a plan task too until the way back
-- adds them again. It reads plan rows as this file writes them: the default plans
-- are the rows its own first step writes for the default steps (version 0, source default, the
-- task default with steps_by_default), so they stay after the way back, and so do the stamped
-- phases rows, which the release before reads as rows of their step, but for an issue held with no
-- phase for its hold, whose plan the way back deletes and whose stamped rows it unstamps (below).
-- It names no issue_state: it writes the phase itself, and its writes leave the column as it
-- stands until the way back drops it.
--
-- Run each way back only where recorded and absent from the destination release, in the reverse
-- of the store's recorded application order ("The ways back a rollback runs" in
-- docs/kubernetes/the-ways-back-a-rollback-runs.md). No migration stamp or prose release inventory replaces that order.
-- The declared-wait way back removes its index and column before this folds runs. This block
-- keeps start_commit and end_commit where present and preserves the kept record: step commits
-- can be undone before or after this conversion, as the recorded application order requires.
-- It restores sign_off_generation and sign_off_unproved before sign_off_wake reads them.
-- It also deletes queued task_pull_requests_close and task_copy_remove rows, which the preceding
-- decoder does not know. Their kinds are Go constants alone and need no registration migration.
-- A removed task's pull request then stays open and its working copy stays in the issue's clone.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack), run with every project's daemon on the
-- database stopped, before the release before starts, through psql '<postgres_dsn>' -X -v
-- ON_ERROR_STOP=1. It first copies the entry each place's runs raised back onto the phases rows the
-- release before reads it from, while step_starts still holds them: onto the row of the run's step
-- (its role, task and place), the facts of the place's latest run that raised an entry, the one of
-- its highest entry, where that row's own entry is not above it; and onto the row now of each role
-- whose rows hold no entry as high as its runs' highest (the row the release before picks, the
-- highest entry, then the later step), as a role whose rows a new generation folded holds them,
-- that run's facts, so the release before's next raise rises above every entry this release
-- raised. The given task goes with the entry it was given for, and the moment the run started is
-- when its entry was raised. Then it folds step_starts back to one row for each place, keeping the
-- latest run of each (the highest starts), drops the index of the open runs, renames claim back to
-- agent and its index back to step_starts_running_agent, writes the key (issue, task, kind, place)
-- again, adds again the seven columns of plan_tasks this file drops, with the checks
-- 20261204000100_task_held wrote, empty on every task ('' and, for children_wait_readmission,
-- null), as the release before writes a task that holds no start, gives each issue held with no
-- phase for its hold whose task holds hold_origin_unknown back the record the release before held
-- of it, a hold of no phase with no plan rows: it sets each phases row the fill stamped with that
-- task back to no step (step_task '', step_place 0), since a task whose origin is unknown has run
-- no step since the upgrade, and deletes the plan of that generation (issue_plans, with its tasks
-- and steps), keeping plan_branches and run_retros. It drops every column this file adds to
-- step_starts, the role of each run among them, to issues (issue_state) and to plan_tasks
-- (hold_origin_unknown, with its check, and legacy_phase_counts), drops the function step_run_role, writes
-- claim_agent_from_steps back as 20261203110224_claim_session_agent wrote it and
-- issues_hold_reason_follows_hold back as 0020_hold_reason_and_controller_notice wrote it, and
-- deletes this migration's version row, so the roll forward runs this file again.
-- 20261117064152_step_starts_roll_forward, which a later rollback's way back re-arms, then reads
-- the table it was written for. What the fold costs is the earlier runs of each place, which the
-- release before keeps no row of: Dispatch keeps their step records, and the roll forward writes
-- one row for each place again, taking each run's entry from the phases row that stands for its
-- step again.
-- What the role costs is the role a run ran as where a later version
-- of the plan changed it: the release before reads the role of a run from the plan rows in force,
-- and the roll forward fills it from those again. What the columns of plan_tasks cost is the
-- parent each task's block names, which the way back does not restore, since no row of this
-- release holds it: the release before reads parent_ref only to refuse a later version that
-- changes a running task's parent (its heldPlan, plan.RunningChange), so it reads each task as one
-- whose block names no parent, and a later version that keeps the parent of a running task is
-- refused as one that adds a parent, until its owner stops the task (stop_task) and gives the
-- version again; a waiting or stopped task takes it as any change. The part and the owner's role
-- were '' on every row, and so was each task's held start, which the migration refused to drop.
-- What the unknown origin of a hold costs: the release before reads such an issue as it did before
-- the upgrade, a hold of no phase with no plan rows. It cannot hold a plan beside a hold of no
-- phase, since its aggregate write refuses an issue whose plan rows put it at another phase or
-- hold than its copy names, and a task held at no act reads to it as held from admitted; so a plan
-- version its owner gave such an issue after the upgrade, the task's stop and its hold's reasons go
-- with the plan. The issue's copy keeps an escalated or task-stopped reason until the release
-- before's first write of the issue clears it, under 0020's body, which clears every reason with no
-- held_from. The roll forward writes the default plan again from the copy, stopped where the copy
-- still names task-stopped, held otherwise, and fills hold_origin_unknown again. Each
-- statement runs again with no error, so a second rollback before any roll forward leaves the
-- store as the first left it: the copy of the entries runs only while step_starts holds them, the
-- return of a hold of no phase only while plan_tasks holds hold_origin_unknown, the rename runs
-- only while the column is claim, a column is added only where it is missing and a check after its
-- drop, and every other statement names what it drops with if exists, or writes what stands
-- already.
--
-- The sign-off backfill of 20261206053940 reads plan_tasks.merges, while the workflow derives
-- the task that merges as the one task no other task needs (record.StoredPlan.MergingTask).
-- The way back writes that derived task into merges for each generation with exactly one such
-- task, and false for the others, before main's sign-off way back and roll forward can run.
--
-- Sign-offs are obligations of an acceptance place, not starts. step_sign_offs keeps them apart
-- from runs. The upgrade moves main's markers before the run fill. A row explicitly marked
-- sign_off_placeholder by this migration's way back is removed only while it still has count 0,
-- ended, no agent and no record. Main's unmarked rows of that same shape cannot be distinguished
-- from ended uncounted runs, so they remain runs. The way back restores the per-place markers
-- and writes a marked count-0 ended placeholder only where no real run remains.
--
-- begin;
-- delete from outbox where kind in ('task_pull_requests_close', 'task_copy_remove');
-- do $$ begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'step_starts'
--       and column_name = 'role') then
--     update phases p set entry = e.entry, entry_task = e.entry_task, entry_given_task = e.given_task,
--         entry_given_entry = case when e.given_task = '' then 0 else e.entry end,
--         entry_given_generation = case when e.given_task = '' then 0 else e.generation end,
--         entry_from = nullif(e.entry_from, ''), entry_moved_back = e.entry_moved_back,
--         entry_raised_at = coalesce(e.started_at, p.entry_raised_at)
--       from (select distinct on (issue, role, task, place) issue, role, task, place, generation, entry, entry_task, given_task,
--           entry_from, entry_moved_back, started_at
--         from step_starts where entry > 0 and role <> '' order by issue, role, task, place, entry desc) e
--       where p.issue = e.issue and p.role = e.role and p.step_task = e.task and p.step_place = e.place and p.entry <= e.entry;
--     update phases p set entry = e.entry, entry_task = e.entry_task, entry_given_task = e.given_task,
--         entry_given_entry = case when e.given_task = '' then 0 else e.entry end,
--         entry_given_generation = case when e.given_task = '' then 0 else e.generation end,
--         entry_from = nullif(e.entry_from, ''), entry_moved_back = e.entry_moved_back,
--         entry_raised_at = coalesce(e.started_at, p.entry_raised_at)
--       from (select distinct on (issue, role) issue, role, generation, entry, entry_task, given_task, entry_from,
--           entry_moved_back, started_at
--         from step_starts where entry > 0 and role <> '' order by issue, role, entry desc) e
--       where p.issue = e.issue and p.role = e.role
--         and not exists (select 1 from phases held where held.issue = p.issue and held.role = p.role and held.entry >= e.entry)
--         and (p.step_task, p.step_place) = (select now_row.step_task, now_row.step_place from phases now_row
--           where now_row.issue = p.issue and now_row.role = p.role
--           order by now_row.entry desc, now_row.step_task collate "C" desc, now_row.step_place desc limit 1);
--   end if;
-- end $$;
-- delete from step_starts s using step_starts later
--   where later.issue = s.issue and later.task = s.task and later.kind = s.kind and later.place = s.place and later.starts > s.starts;
-- drop index if exists step_starts_open_run;
-- alter table step_starts drop constraint if exists step_starts_pkey, drop constraint if exists step_starts_claim_check;
-- do $$ begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'step_starts'
--       and column_name = 'claim') then
--     alter table step_starts rename column claim to agent;
--   end if;
-- end $$;
-- alter index if exists step_starts_running_claim rename to step_starts_running_agent;
-- alter table step_starts add primary key (issue, task, kind, place);
-- alter table step_starts drop column if exists generation, drop column if exists entry, drop column if exists entry_task,
--   drop column if exists given_task, drop column if exists entry_from, drop column if exists entry_moved_back,
--   drop column if exists plan_artifact, drop column if exists plan_version, drop column if exists branch,
--   drop column if exists pr_repo, drop column if exists pr_number, drop column if exists role;
-- drop function if exists step_run_role(text, bigint, text, text, integer);
-- create or replace function claim_agent_from_steps(claim_issue text, claim_token text) returns text language sql stable as $$
--   select case when p.agent_key <> '' then 'key:' || p.agent_key else 'step:' || p.position || ':' || p.task end
--   from plan_steps p
--   left join (select task, place, (record->>'generation')::bigint as generation
--       from step_starts
--       where issue = claim_issue and agent = claim_token and kind = 'step' and record ? 'generation'
--       order by started_at desc nulls last limit 1) s
--     on p.generation = s.generation and p.task = s.task and p.position = s.place
--   where p.issue = claim_issue and p.agent_key <> 'owner' and p.agent <> ''
--     and p.agent = substring(claim_token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$')
--   order by s.place is not null desc, p.generation desc, p.task desc, p.position desc
--   limit 1
-- $$;
-- alter table plan_tasks add column if not exists part_of text not null default '',
--   add column if not exists owner_role text not null default '', add column if not exists parent_ref text not null default '',
--   add column if not exists children_wait_start text not null default '', add column if not exists children_wait_task text not null default '',
--   add column if not exists children_wait_reason text not null default '', add column if not exists children_wait_readmission jsonb;
-- alter table plan_tasks drop constraint if exists plan_tasks_children_wait_start_check,
--   add constraint plan_tasks_children_wait_start_check
--     check (children_wait_start in ('', 'planning', 'implementing', 'testing', 'reviewing', 'step', 'accepting')),
--   drop constraint if exists plan_tasks_children_wait_task_check,
--   add constraint plan_tasks_children_wait_task_check check ((children_wait_start = '') = (children_wait_task = '')),
--   drop constraint if exists plan_tasks_children_wait_reason_check,
--   add constraint plan_tasks_children_wait_reason_check check ((children_wait_start = '') = (children_wait_reason = ''));
-- do $$ begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'plan_tasks'
--       and column_name = 'hold_origin_unknown') then
--     update phases p set step_task = '', step_place = 0
--       from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
--       where t.hold_origin_unknown and i.phase = 'held' and i.held_from is null and p.issue = t.issue and p.step_task = t.task;
--     delete from issue_plans plan using plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
--       where t.hold_origin_unknown and i.phase = 'held' and i.held_from is null
--         and plan.issue = t.issue and plan.generation = t.generation;
--   end if;
-- end $$;
-- alter table plan_tasks drop constraint if exists plan_tasks_hold_origin_unknown_check, drop column if exists hold_origin_unknown,
--   drop column if exists legacy_phase_counts;
-- with sinks as (
--   select t.issue, t.generation, t.task from plan_tasks t
--   where not exists (select 1 from plan_tasks dependent
--     where dependent.issue = t.issue and dependent.generation = t.generation and t.task = any(dependent.needs))
-- ), merging as (
--   select issue, generation, min(task) as task from sinks group by issue, generation having count(*) = 1
-- )
-- update plan_tasks t set merges = exists (
--   select 1 from merging m where m.issue = t.issue and m.generation = t.generation and m.task = t.task);
-- create or replace function issues_hold_reason_follows_hold() returns trigger language plpgsql as $$
-- begin
--   if new.held_from is null then
--     new.hold_reason := null;
--   end if;
--   return new;
-- end $$;
-- alter table issues drop column if exists issue_state;
-- alter table step_starts add column if not exists sign_off_generation bigint,
--   add column if not exists sign_off_unproved text check (sign_off_unproved is null or sign_off_generation is not null),
--   add column if not exists sign_off_placeholder boolean not null default false;
-- do $$ begin
--   if to_regclass('step_sign_offs') is not null then
--     update step_starts set sign_off_generation = null, sign_off_unproved = null;
--     insert into step_starts (issue, task, kind, place, starts, agent, run, sign_off_generation, sign_off_unproved, sign_off_placeholder)
--     select issue, task, kind, place, 0, '', 'ended', generation, unproved, true from step_sign_offs
--     on conflict (issue, task, kind, place) do update
--       set sign_off_generation = excluded.sign_off_generation, sign_off_unproved = excluded.sign_off_unproved;
--   end if;
-- end $$;
-- drop table if exists step_sign_offs;
-- delete from schema_version where version = 20261207052831;
-- commit;
create table if not exists step_sign_offs (
  issue text not null,
  task text not null,
  kind text not null,
  place integer not null,
  generation bigint not null,
  unproved text,
  primary key (issue, task, kind, place)
);
do $$ begin
  if exists (select 1 from information_schema.columns where table_schema = current_schema()
      and table_name = 'step_starts' and column_name = 'sign_off_generation') then
    insert into step_sign_offs (issue, task, kind, place, generation, unproved)
    select issue, task, kind, place, sign_off_generation, sign_off_unproved
      from step_starts where sign_off_generation is not null
    on conflict (issue, task, kind, place) do update
      set generation = excluded.generation, unproved = excluded.unproved;
  end if;
  if exists (select 1 from information_schema.columns where table_schema = current_schema()
      and table_name = 'step_starts' and column_name = 'sign_off_placeholder') then
    delete from step_starts where sign_off_placeholder and starts = 0 and run = 'ended' and agent = '' and record is null;
  end if;
end $$;
alter table step_starts drop column if exists sign_off_generation, drop column if exists sign_off_unproved,
  drop column if exists sign_off_placeholder;

create temporary table step_runs_unplanned on commit drop as
with unplanned as (
  select i.key as issue, i.generation, i.phase, i.status, coalesce(i.hold_reason, '') as hold_reason,
    -- Where the task stands (record.PlacedAt), or the start a wait on children holds.
    case when i.phase = 'held' and i.held_from is not null then i.held_from
      when i.phase = 'awaiting_children' then coalesce(i.children_wait_start, '')
      else i.phase end as at,
    -- Where the issue stands (record.StandsAt).
    case when i.phase = 'held' and i.hold_reason = 'children' then 'retro'
      when i.phase = 'held' and i.held_from is not null then i.held_from
      else i.phase end as stands
  from issues i
  where not exists (select 1 from issue_plans plan where plan.issue = i.key and plan.generation = i.generation)
    and (exists (select 1 from step_starts s where s.issue = i.key
          and coalesce((s.record->>'generation')::bigint, i.generation) = i.generation)
      or exists (select 1 from phases p where p.issue = i.key and p.entry_given_entry > 0
          and p.entry_given_generation = i.generation)
      or i.phase not in ('admitted', 'awaiting_person', 'verifying', 'done'))
), placed as (
  select u.*,
    case when u.at in ('planning', 'implementing', 'testing', 'reviewing', 'accepting') then 'step'
      when u.at = 'retro' then 'retro'
      when u.at in ('merging', 'verifying') or u.at = 'done' and u.status = 'done' then 'merge'
      else '' end as running_kind,
    coalesce(array_position(array['planning', 'implementing', 'testing', 'reviewing', 'accepting'], u.at), 0) as position
  from unplanned u
)
select p.*,
  case when p.phase = 'held' and p.hold_reason = 'task-stopped' then 'stopped'
    when p.phase = 'held' then 'held'
    when p.phase = 'verifying' or p.phase = 'done' and p.status = 'done' then 'done'
    when p.phase = 'done' then 'left'
    when p.running_kind = '' then 'waiting'
    else 'running' end as state,
  case when p.phase = 'held' and p.hold_reason in ('escalated', 'children') then p.hold_reason else '' end as task_hold_reason,
  p.stands in ('retro', 'merging', 'verifying') or p.phase = 'done' and p.status = 'done' as past_retro
from placed p;

insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
select issue, generation, 0, 'default', '', '', now() from step_runs_unplanned;

alter table plan_tasks add column legacy_phase_counts boolean not null default false;

insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state, hold_reason, running_kind,
  position, branch, pass, rounds, conflict_rounds, backward_moves, cap_told, legacy_phase_counts)
select u.issue, u.generation, 'default', 0, 'The project''s default steps.', true, u.state, u.task_hold_reason, u.running_kind,
  u.position, 'legion/' || u.issue, coalesce(c.pass, 0), coalesce(c.rounds, 0), coalesce(c.conflict_rounds, 0),
  coalesce(c.backward_moves, '{}'::jsonb), coalesce(c.cap_told, 0), u.stands not in ('admitted', 'awaiting_person')
from step_runs_unplanned u
left join lateral (select p.pass, p.rounds, p.conflict_rounds, p.backward_moves, p.cap_told from phases p
    where p.issue = u.issue and p.role = 'implementer'
    order by p.entry desc, p.step_task desc, p.step_place desc limit 1) c on true;

insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
select u.issue, u.generation, 'default', step.position, step.role, step.type, step.agent_key, step.agent
from step_runs_unplanned u
cross join (values (1, 'planner', 'planning', '', 'planner'), (2, 'implementer', 'implementation', '', 'implementer'),
  (3, 'tester', 'testing', '', 'tester'), (4, 'reviewer', 'review', '', 'reviewer'),
  (5, 'acceptance', 'review', 'owner', '')) step (position, role, type, agent_key, agent);

insert into plan_branches (issue, generation, branch, one_task)
select issue, generation, 'legion/' || issue, true from step_runs_unplanned
on conflict do nothing;

update run_retros r set retro_beside_merge = false
from step_runs_unplanned u
where r.issue = u.issue and r.generation = u.generation and r.retro_beside_merge;

update phases p set step_task = 'default', step_place = case p.role when 'planner' then 1 when 'tester' then 3
    when 'reviewer' then 4 when 'merger' then 0 else case when u.past_retro then 0 else 2 end end
from step_runs_unplanned u
where p.issue = u.issue and p.step_task = '' and p.role in ('planner', 'implementer', 'tester', 'reviewer', 'merger');

alter table step_starts rename column agent to claim;
alter index step_starts_running_agent rename to step_starts_running_claim;
alter table step_starts
  add column generation bigint,
  add column entry bigint not null default 0,
  add column entry_task text not null default '',
  add column given_task text not null default '',
  add column entry_from text not null default '',
  add column entry_moved_back boolean not null default false,
  add column plan_artifact text not null default '',
  add column plan_version integer not null default 0,
  add column branch text not null default '',
  add column pr_repo text,
  add column pr_number integer,
  add column role text not null default '';

-- The role a run's step runs as, the one statement of that rule: the fill below writes each run's
-- by it, from the plan rows in force now, and each start writes its run's in the insert
-- (record.Store.StartRun). The merger at a merge, the implementer at a retro, and at a step the
-- issue's own architect where the plan step at the run's task and place, at its generation, names
-- the key owner, else the role that step names; on the task default of a generation with no plan
-- rows, the role of its place on today's line (record.TodaysSteps, record.PlaceRole); '' for a step
-- no plan step names.
create function step_run_role(run_issue text, run_generation bigint, run_task text, run_kind text, run_place integer)
  returns text language sql stable as $$
  select case run_kind when 'merge' then 'merger' when 'retro' then 'implementer' else coalesce(
      (select case when step.agent_key = 'owner' then 'architect' else step.role end from plan_steps step
        where step.issue = run_issue and step.generation = run_generation and step.task = run_task and step.position = run_place),
      case when run_task = 'default' and not exists (select 1 from issue_plans plan
          where plan.issue = run_issue and plan.generation = run_generation)
        then (array['planner', 'implementer', 'tester', 'reviewer', 'architect'])[run_place] end,
      '') end
$$;

with kept as (
  select s.issue, s.task, s.kind, s.place, coalesce((s.record->>'generation')::bigint, i.generation, 0) as generation,
    i.generation as current, i.project
  from step_starts s left join issues i on i.key = s.issue
), worked as (
  select k.*,
    -- The role its step runs as, from the plan rows in force now.
    step_run_role(k.issue, k.generation, k.task, k.kind, k.place) as role,
    coalesce(nullif((select task.branch from plan_tasks task
        where task.issue = k.issue and task.generation = k.generation and task.task = k.task), ''), 'legion/' || k.issue) as branch
  from kept k
)
update step_starts s set generation = w.generation, role = w.role,
  -- A row of no role that holds no claim gets a null one, which the column's not-null rule refuses, naming the row.
  claim = case when s.claim <> '' then s.claim else 'legion-' || regexp_replace(lower(w.project), '[^a-z0-9]', '', 'g') || '-'
    || lower(split_part(s.issue, '-', 1)) || '-' || split_part(s.issue, '-', 2) || '-' || nullif(w.role, '') end,
  entry = coalesce(entered.entry, 0), entry_task = coalesce(entered.entry_task, ''),
  given_task = coalesce(entered.entry_given_task, ''), entry_from = coalesce(entered.entry_from, ''),
  entry_moved_back = coalesce(entered.entry_moved_back, false),
  plan_artifact = coalesce(given.artifact_id, ''), plan_version = coalesce(given.version, 0),
  branch = w.branch, pr_repo = opened.repo, pr_number = opened.number
from worked w
-- The row that stands for the step: the row of the step, else the role's row of no step, which the
-- release before read the step's entry from until the step's own row stood (record.StepRowOf;
-- record's legacyRowEntry reads by the same rule for a place with no run).
left join lateral (select p.entry, p.entry_task, p.entry_given_task, p.entry_from, p.entry_moved_back from phases p
    where w.generation = w.current and p.issue = w.issue and p.role = w.role
      and (p.step_task = w.task and p.step_place = w.place or p.step_task = '' and p.step_place = 0)
    order by p.step_task = '' limit 1) entered
  on true
left join lateral (select plan.artifact_id, plan.version from issue_plans plan
    where plan.issue = w.issue and plan.generation = w.generation order by plan.version desc limit 1) given on true
-- The own pull request of the run's branch in the issue's repository, linked or not, as record's
-- ownOnBranch and pickOwnRow choose it: a merge as the task's own first; never an open row that
-- follows a merge of its branch onto its base; then, of the rows not closed, the lowest number onto
-- the issue's default branch, else the lowest number; where every row closed unmerged, the highest.
left join lateral (select pr.repo, pr.number from pull_requests pr join issues i on i.key = pr.issue
    where w.generation = w.current and pr.issue = w.issue and pr.branch = w.branch
      and (coalesce(nullif(i.github_repo, ''), i.repo, '') = '' or lower(pr.repo) = lower(coalesce(nullif(i.github_repo, ''), i.repo)))
      and not (pr.state = 'open' and pr.base <> '' and exists (select 1 from pull_requests m
        where m.issue = pr.issue and m.branch = pr.branch and m.base = pr.base and lower(m.repo) = lower(pr.repo)
          and m.state = 'merged' and not m.merged_into_issue_base))
    order by pr.merged_as_own desc, pr.state <> 'closed' desc,
      (pr.state <> 'closed' and i.default_branch <> '' and pr.base = i.default_branch) desc,
      case when pr.state <> 'closed' then pr.number end, pr.number desc
    limit 1) opened on true
where s.issue = w.issue and s.task = w.task and s.kind = w.kind and s.place = w.place;

alter table step_starts
  alter column generation set not null,
  alter column entry drop default,
  alter column branch drop default,
  alter column role drop default,
  add constraint step_starts_claim_check check (claim <> ''),
  add constraint step_starts_generation_check check (generation >= 0),
  add constraint step_starts_pull_request_check check ((pr_repo is null) = (pr_number is null)),
  drop constraint step_starts_pkey,
  add primary key (issue, generation, task, kind, place, starts);

create unique index step_starts_open_run on step_starts (issue, task, kind, place) where run = 'open';

create or replace function claim_agent_from_steps(claim_issue text, claim_token text) returns text language sql stable as $$
  select case when p.agent_key <> '' then 'key:' || p.agent_key else 'step:' || p.position || ':' || p.task end
  from plan_steps p
  left join (select task, place, generation
      from step_starts
      where issue = claim_issue and claim = claim_token and kind = 'step'
      order by started_at desc nulls last, starts desc limit 1) s
    on p.generation = s.generation and p.task = s.task and p.position = s.place
  where p.issue = claim_issue and p.agent_key <> 'owner' and p.agent <> ''
    and p.agent = substring(claim_token from '^legion-[^-]+-[^-]+-[^-]+-(.+)$')
  order by s.place is not null desc, p.generation desc, p.task desc, p.position desc
  limit 1
$$;

-- No start held on a task, and no second copy of the plan's task tree. A task that still holds a
-- start of its own stops the migration, naming it, before any column is dropped.
do $$
declare
  found_issue text;
  found_generation bigint;
  found_task text;
  found_start text;
begin
  select issue, generation, task, children_wait_start into found_issue, found_generation, found_task, found_start
    from plan_tasks where children_wait_start <> '' order by issue, generation, task limit 1;
  if found then
    raise exception 'task % of % at generation % holds the start of % that its issue''s open Dispatch children hold (plan_tasks.children_wait_start), and this release keeps every such start on the issue alone: with the release before running, let the issue''s open children finish, so the return sends that start, or take the issue out of the workflow with a person''s Dispatch status, such as backlog, which its project''s daemon writes done; either clears the task''s start. Then upgrade again',
      found_task, found_issue, found_generation, found_start;
  end if;
end
$$;

alter table plan_tasks
  drop column part_of,
  drop column owner_role,
  drop column parent_ref,
  drop column children_wait_start,
  drop column children_wait_task,
  drop column children_wait_reason,
  drop column children_wait_readmission;

-- A hold of no known origin, kept on its task (record.PlanTask.HoldOriginUnknown): each held or
-- stopped task at no act, its hold not for its children, of an issue that stands held with no
-- phase for its hold at the task's generation. It runs after every plan above is written, so it
-- also finds the plan step_runs_unplanned writes again on a roll forward for such an issue, whose
-- plan the way back deleted.
alter table plan_tasks add column hold_origin_unknown boolean not null default false,
  add constraint plan_tasks_hold_origin_unknown_check check (not hold_origin_unknown
    or (state in ('held', 'stopped') and running_kind = '' and position = 0 and hold_reason <> 'children'));
update plan_tasks t set hold_origin_unknown = true
from issues i
where i.key = t.issue and i.generation = t.generation and i.phase = 'held' and i.held_from is null
  and t.state in ('held', 'stopped') and t.running_kind = '' and t.position = 0 and t.hold_reason <> 'children';

-- A hold's reason ends with the hold, the issue's standing in held, so a hold whose copy names no
-- phase (held_from null, record.Store.PutStanding) keeps its reason.
create or replace function issues_hold_reason_follows_hold() returns trigger language plpgsql as $$
begin
  if new.phase <> 'held' then
    new.hold_reason := null;
  end if;
  return new;
end $$;

-- The issue's own state, which no task row and no Dispatch fact holds (record.Issue.OwnState),
-- filled from the phase each issue stands in.
alter table issues add column issue_state text not null default ''
  constraint issues_issue_state_check check (issue_state in ('', 'admitted', 'verifying', 'done'));
update issues set issue_state = phase where phase in ('admitted', 'verifying', 'done');
