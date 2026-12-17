-- 20261210194455_fix_beside_steps.up.sql — the fixes that run beside a task's other steps.
-- Records whether a task's run takes fixes, each fix and CI failure, the check of a fix's step,
-- the fix a step runs beside and its push branch, and the adoption of a fix's pending delivery.
-- Its outbox kinds, which read a failed job, tell steps of CI and delete branches beside fixes,
-- are Go constants alone.
--
-- plan_tasks.fixes_ci says the task's run takes a fix when a check that a CI job runs fails at the
-- task's head (record.PlanTask.FixesCI). fixes_settled says its first plan selected that value,
-- including false, so a stop before its first step does not select again when that step starts.
-- New rows and plans waiting at generation 0 start unselected. The upgrade settles each existing
-- positive-generation row off, including an owner's plan registered before its first step:
-- those runs take no fix. A later registration inherits its run's value and settlement bit.
-- The check refuses enabled but unselected rows. A hand-over keeps both facts with the ongoing
-- run; a copy for a fresh run clears both, and its first plan chooses again.
-- The task hold's reason also admits fix and ci, alongside the incoming task-held reasons. The
-- way back takes those two reasons off each task they hold before restoring the earlier reason
-- check: the task stays held, with no reason, as the release before holds the task of a plain hold.
--
-- task_fixes holds each fix of a task, numbered from 1 (record.TaskFix): the check and the head it
-- started for, the place of the step it runs again and the entry it raised, its state (reading
-- while the daemon reads the failed job, running once its entry is raised, then ended), and how it
-- ended. pushed holds, for each role, the head of that role's branch beside the fix that a push
-- showed, '{}' for none. move_carried says a start of the task carried the fix's move of the task's
-- working copy (record.TaskFix.MoveCarried), so no later start moves that copy for the fix. reports
-- holds the reports of the steps beside the fix that failed to its own step while it read its job,
-- which the task of its start speaks, since no message can name an entry the fix has not raised
-- yet (record.TaskFix.Reports), '' for none. The way back's drop of task_fixes drops both with the
-- table. A task holds at most one fix that is reading
-- or running (task_fixes_one_open). ci_failures holds each failure of a CI check at a head of a task
-- once (record.CIFailure): whom it went to, the fix that took it and whether the owner was told.
--
-- step_starts.fix_check is the check a fix's record names, beside the start_commit and end_commit
-- columns already supplied by 20261208143936_step_commits. beside_fix is the latest fix beside
-- the step's start; push_branch is the branch it pushes to. Each later start writes them again.
-- pending_task_deliveries.fix is the fix a delivery's task is of, fix_from the head its working
-- copy starts at, move_to the head the task's copy moves to, and fix_branch the fix's branch.
-- Every default means no check, no fix, no branch and no move.
--
-- The kind fix_job_read reads a fix's failed job from Dispatch before the fix starts
-- (record.FixJobRead), ci_news tells a step of a task a CI report or a change of Dispatch's state
-- (record.CINews), and beside_branches_delete deletes the branches beside a fix on GitHub
-- (record.BesideBranchesDelete). Each kind is a record.OutboxKind constant with no store row, as
-- 20261207062440_drop_outbox_kinds makes every kind, so this migration writes no kind and its way
-- back removes none. issues.hold_reason has no check, so the hold reasons fix and ci need no
-- schema.
--
-- There is no down file: migrations here are forward-only. The way back is the transaction
-- that ends this header (migrations.WayBack), run with every daemon of the database stopped
-- before the earlier image is pinned, through PGPASSFILE=<pgpass file> psql '<postgres_url>'
-- -X -v ON_ERROR_STOP=1, with <PROJECT> the key of the project whose daemon rolls back.
-- Run the way back of each migration recorded by the store but absent from the target release,
-- newest release first, not timestamp order. Run this release's way back before the check-state
-- release's ways back (docs/rollbacks/20261207134402_check_states.md), then follow their order.
-- Keep 20261208143936_step_commits in place unless the target also lacks it; its own way back
-- removes its columns and keys after this one. Every project sharing the database moves together.
--
-- The block runs once for each project: a later run drops nothing again, and deletes and strips
-- that project's rows. The release before decodes a notice, a controller notice, a supervise row,
-- an update ask and a step record strictly, and fails at every attempt a row that carries what it
-- does not know. So the block deletes the queued ci-failed notices and the queued starts of a fix,
-- takes moveTo off each other start, takes branch, ownFix and fixReads off each queued update ask,
-- and takes fixCheck off each queued step record and kept start. It preserves startCommit and
-- endCommit: those keys and their columns belong to 20261208143936_step_commits, whose way back
-- runs separately when the target lacks it.
-- A release before the fields of a CI message (record.RoleMessage's
-- PullRequest, Head, Check, CICase, Checks and Statuses) decodes a role message strictly too, and
-- this release queues such messages: a settlement's, and the implementer's of a failed CI job. So
-- the block takes pull_request, head, check, ci_case, checks and statuses off each queued role
-- message, which keeps its role and its body, the sentence the six were written beside. It takes
-- the fix that owns a merge forward off the pull request's record of it and off each earlier
-- landing it keeps, and leaves every other member and each landing in its order. Four
-- statements take the rows of every project: the two deletes of the fix's outbox kinds, since the
-- way back of 20261207062440_drop_outbox_kinds, which a rollback past that migration runs after
-- this one, adds outbox_kind_fkey again over every row of every project and refuses a row of a
-- kind its list does not hold; the delete of a pending delivery of a fix, which goes with the
-- columns that name it; and the task statement, since the reason check written again below
-- refuses fix and ci on any task, so it takes those reasons off the tasks of every project. The
-- delete of a pending delivery reads the column through the row's JSON, so a later run, which
-- finds the column dropped, deletes nothing.
-- An issue held for its fix or for its checks is a plain hold after the block, and its task stays
-- held, with no reason, as the release before holds the task of a plain hold, so a retry of the
-- release before releases both (record's ReleaseTask refuses a task that is not held). Each
-- deleted notice is one its architect is never told, and each deleted start a fix that does not
-- run; the failed check stands on the pull request, where the release before reads it. A deleted
-- ci_news row is a report or a prompt that nobody gets; a step starts by reading Dispatch, so none
-- is owed after the block. The branches legion-beside/… on GitHub stay: each holds the commits of
-- a step beside a fix, which a person reads before deleting it
-- (docs/rollbacks/20261210194455_fix_beside_steps.md lists them).
--
-- begin;
-- delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'ci-failed' and split_part(issue, '-', 1) = '<PROJECT>';
-- delete from outbox where kind = 'fix_job_read';
-- delete from outbox where kind in ('ci_news', 'beside_branches_delete');
-- update outbox set payload = payload - 'branch' - 'ownFix' - 'fixReads' where kind = 'update_ask' and payload ?| array['branch', 'ownFix', 'fixReads'] and split_part(issue, '-', 1) = '<PROJECT>';
-- delete from outbox where kind = 'supervise' and (payload ? 'fix' or payload ? 'fixFrom') and split_part(issue, '-', 1) = '<PROJECT>';
-- update outbox set payload = payload - 'moveTo' where kind = 'supervise' and payload ? 'moveTo' and split_part(issue, '-', 1) = '<PROJECT>';
-- update outbox set payload = payload - 'fixCheck' where kind = 'step_record' and payload ? 'fixCheck' and split_part(issue, '-', 1) = '<PROJECT>';
-- update outbox set payload = payload - 'pull_request' - 'head' - 'check' - 'ci_case' - 'checks' - 'statuses' where kind = 'role_message' and payload ?| array['pull_request', 'head', 'check', 'ci_case', 'checks', 'statuses'] and split_part(issue, '-', 1) = '<PROJECT>';
-- update step_starts set record = record - 'fixCheck' where record ? 'fixCheck' and split_part(issue, '-', 1) = '<PROJECT>';
-- update pull_requests set merge_forward = (merge_forward - 'fix') || case when jsonb_typeof(merge_forward->'earlier') = 'array' then jsonb_build_object('earlier', (select coalesce(jsonb_agg(landed - 'fix' order by at), '[]'::jsonb) from jsonb_array_elements(merge_forward->'earlier') with ordinality as earlier(landed, at))) else '{}'::jsonb end where (merge_forward ? 'fix' or jsonb_path_exists(merge_forward, '$.earlier[*].fix')) and split_part(issue, '-', 1) = '<PROJECT>';
-- delete from pending_task_deliveries delivery where (to_jsonb(delivery) ->> 'fix')::int > 0;
-- alter table pending_task_deliveries drop column if exists move_to, drop column if exists fix_from, drop column if exists fix, drop column if exists fix_branch;
-- update issues set hold_reason = null where hold_reason in ('fix', 'ci') and split_part(key, '-', 1) = '<PROJECT>';
-- update plan_tasks set state = 'held', hold_reason = '' where hold_reason in ('fix', 'ci');
-- alter table step_starts drop column if exists push_branch, drop column if exists beside_fix, drop column if exists fix_check;
-- drop table if exists ci_failures;
-- drop table if exists task_fixes;
-- alter table plan_tasks drop column if exists fixes_ci, drop column if exists fixes_settled;
-- alter table plan_tasks drop constraint plan_tasks_hold_reason_check;
-- alter table plan_tasks add constraint plan_tasks_hold_reason_check check (hold_reason in ('', 'escalated', 'children'));
-- delete from schema_version where version = 20261210194455;
-- commit;
alter table plan_tasks add column fixes_ci boolean not null default false,
  add column fixes_settled boolean not null default false,
  add constraint plan_tasks_fixes_settled_check check (not fixes_ci or fixes_settled);
update plan_tasks set fixes_settled = true where generation > 0;
alter table plan_tasks drop constraint plan_tasks_hold_reason_check;
alter table plan_tasks add constraint plan_tasks_hold_reason_check
  check (hold_reason in ('', 'escalated', 'children', 'fix', 'ci'));
create table task_fixes (
  issue text not null, generation bigint not null, task text not null,
  fix int not null check (fix > 0),
  state text not null check (state in ('reading', 'running', 'ended')),
  check_id text not null, head text not null, place int not null check (place > 0),
  entry bigint not null default 0,
  got_report boolean not null default false,
  return_to int not null default 0 check (return_to >= 0),
  failed boolean not null default false,
  end_head text not null default '',
  result text not null default '' check (result in ('', 'passed', 'failed', 'stopped')),
  job_name text not null default '', job_url text not null default '', read_failed text not null default '',
  claim_failed text not null default '',
  way int not null default 0 check (way between 0 and 4),
  move_carried boolean not null default false, reports text not null default '',
  pushed jsonb not null default '{}', started_at timestamptz, ended_at timestamptz,
  primary key (issue, generation, task, fix));
create unique index task_fixes_one_open on task_fixes (issue, generation, task) where state in ('reading', 'running');
create table ci_failures (
  issue text not null, generation bigint not null, task text not null,
  check_id text not null, head text not null,
  went_to text not null check (went_to in ('fix', 'implementer', 'merger', 'owner')),
  fix int not null default 0, owner_told boolean not null default false,
  at timestamptz not null,
  primary key (issue, generation, task, check_id, head));
alter table step_starts add column fix_check text not null default '',
  add column beside_fix int not null default 0 check (beside_fix >= 0),
  add column push_branch text not null default '';
alter table pending_task_deliveries add column fix int not null default 0,
  add column fix_from text not null default '', add column move_to text not null default '';
alter table pending_task_deliveries add column fix_branch text not null default '';
