-- 20261206214137_task_attestations.up.sql — passed work and the heads its attesters read.
--
-- run_retros.task_attestations selects the completion rules once per run. Existing rows get
-- false; new run starts get true. MarkRetroStarted writes false for an old run with no row.
-- CarryRunRetro preserves the selection. A missing run row still reads false.
--
-- A task in state passed finished its own steps but is not done. A running step waiting for
-- attestation reserves no agent. passed_head survives phase-row clears. joined_head records
-- a trusted join and then freezes at the last own-step pass; joined_inputs keeps that pass's
-- input snapshot and verified coverage, including head:<task> for its current-tip read.
-- task_attestations keeps each input's verdict, entry and join attempt independently.
-- Clearing or restarting an attesting step does not erase an unaffected input's pass.
--
-- Rollback: stop every daemon using this database, then run the transaction below with
-- psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 before pinning the earlier image. That image has
-- no attestation barrier: passed tasks become done. Steps waiting on attestation become plain
-- running steps at their existing places. Their owners must restart those steps with the
-- earlier image's backward-move/retry path; their old completions are cleared below so a failed
-- report cannot move them. Sessions, claims, branch heads and joins are not reset. Evidence is
-- lost on rollback. At roll-forward existing runs keep the earlier model, since their rows get
-- false again. The earlier image names every column it reads and writes, so added columns do
-- not break its SQL, but its state check and wait decoder require this conversion first.
-- The guarded statements also run after ways back that removed plan_tasks or step_wait.
-- Read-only task_branch rows carry readAttestations, which the earlier image decodes strictly.
-- The way back deletes these computed operations and leaves every ordinary join queued.
-- Follow docs/rollbacks/20261207052831_step_runs.md#release-rollback-order: first
-- 20261210084214_legacy_reviewer_runs, 20261209072212_children_wait_owner,
-- 20261208231848_step_run_waits and 20261207052831_step_runs, then this block, then the rest
-- of this release through 20261204062900_join_wait, before older main releases including
-- 20261208143936_step_commits. Run each way back only where recorded and absent from the
-- destination release. This block clears attestation waits before join_wait narrows their check.
--
-- begin;
-- do $$ begin
--   if to_regclass('plan_tasks') is not null then
--     update plan_tasks set state = 'done' where state = 'passed';
--     if exists (select 1 from pg_attribute where attrelid = to_regclass('plan_tasks') and attname = 'step_wait' and not attisdropped) then
--       update phases p set handoff_commit = '', handoff_record = '', handoff_version = 0,
--         verdict = '', summary = '', completed_at = '0001-01-01 00:00:00+00', decision = null
--         from plan_tasks t where t.issue = p.issue and t.task = p.step_task and t.position = p.step_place and t.step_wait = 'attestation';
--       update plan_tasks set step_wait = '', step_wait_since = null where step_wait = 'attestation';
--       alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
--       alter table plan_tasks add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent'));
--     end if;
--     alter table plan_tasks drop constraint if exists plan_tasks_state_check;
--     alter table plan_tasks add constraint plan_tasks_state_check check (state in ('waiting', 'running', 'held', 'done', 'stopped', 'left'));
--   end if;
-- end $$;
-- delete from outbox where kind = 'task_branch' and payload ? 'readAttestations';
-- drop table if exists task_attestations;
-- alter table if exists plan_tasks drop column if exists passed_head, drop column if exists joined_head, drop column if exists joined_inputs;
-- alter table if exists run_retros drop column if exists task_attestations;
-- delete from schema_version where version = 20261206214137;
-- commit;
alter table run_retros add column task_attestations boolean not null default false;
alter table run_retros alter column task_attestations set default true;

alter table plan_tasks drop constraint if exists plan_tasks_state_check;
alter table plan_tasks add constraint plan_tasks_state_check
  check (state in ('waiting', 'running', 'held', 'passed', 'done', 'stopped', 'left'));
-- A roll forward after a way back that dropped plan_tasks and left step_wait's migration recorded
-- meets plan_tasks with no step_wait column: then there is no wait to widen.
do $$ begin
  if exists (select 1 from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'step_wait' and not attisdropped) then
    alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
    alter table plan_tasks add constraint plan_tasks_step_wait_check
      check (step_wait in ('', 'join', 'agent', 'attestation'));
  end if;
end $$;
alter table plan_tasks
  add column passed_head text not null default '',
  add column joined_head text not null default '',
  add column joined_inputs jsonb not null default '{}'::jsonb check (jsonb_typeof(joined_inputs) = 'object');

create table task_attestations (
  issue text not null,
  generation bigint not null,
  task text not null,
  attester text not null,
  position integer not null check (position > 0),
  entry bigint not null check (entry >= 0),
  attempt integer not null check (attempt >= 0),
  source_head text not null check (source_head <> ''),
  read_head text not null check (read_head <> ''),
  verdict text not null check (verdict in ('pass', 'fail', 'read')),
  report text not null default '',
  primary key (issue, generation, task, attester, position),
  foreign key (issue, generation, task) references plan_tasks (issue, generation, task) on delete cascade,
  foreign key (issue, generation, attester) references plan_tasks (issue, generation, task) on delete cascade
);
