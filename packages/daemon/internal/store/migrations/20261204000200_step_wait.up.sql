-- 20261204000200_step_wait.up.sql — what the step at a running task's place waits for, and since
-- when, and the reason of a start of that step that waits for its agent.
--
-- plan_tasks.step_wait and plan_tasks.step_wait_since are what the step at a running task's place
-- waits for before its start is delivered, and since when (record.PlanTask.StepWait and
-- StepWaitSince, record's SetStepWait): '' nothing, agent its agent, which runs a step of another
-- task of the issue (record.StepWaitAgent). A wait has its moment and no wait has none
-- (plan_tasks_step_wait_since_check). A step that waits is no running step (pods.RunningColumn),
-- and the step that waited longest for an agent is the one that agent takes next
-- (record's AgentWaiters, by step_wait_since, then by task id). A move and a stop of the task end
-- its wait (record's MoveTask and StopTask), and a carried plan keeps it (record's CarryPlan).
--
-- plan_tasks.start_reason is the reason of a start that waits for its agent: the reason the move
-- back or the restart that began the start gave it (record.PlanTask.StartReason), which the start
-- keeps with its wait (record's KeepWaitedStart), so the step that starts after its wait for its
-- agent is told why. A start that waits for nothing keeps none and leaves it '', and so does a
-- start that waits with no reason given. A move of the task clears it, since it was of the place
-- the task left (record's MoveTask), and a carried plan keeps it.
--
-- Each task the upgrade finds keeps its row, with no wait, no moment and no start reason: no
-- release before this one wrote a wait. It changes no outbox kind.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon of the database stopped and before the earlier image is pinned, through psql
-- '<postgres_dsn>' -X -v ON_ERROR_STOP=1: plan_tasks holds the rows of every project that shares the
-- database. It drops the three columns, and with them the two checks this migration adds, and
-- deletes this migration's row. Each statement runs again with no error, where the columns are gone
-- and where plan_tasks itself is gone (the way back of 20261117034837 drops it), so it runs in each
-- project's session of a rollback past that migration too.
--
-- The release before this one names each column of plan_tasks in every statement it runs (its
-- record's PutPlan, CarryPlan and planTaskColumns) and names none of the three, so it boots and
-- writes a task with the columns in place, each at its default, and boots after the transaction too.
-- With the columns dropped and the row deleted, store.apply runs this file again at the roll
-- forward, which adds the columns again, with no wait on any task. What the way back costs is each
-- step's wait and the reason its start kept, which no release before this one writes: a step that
-- waits at the rollback reads under the release before as a running step whose start is due. Only
-- a plan of several tasks, which register_plan takes only from the release of
-- 20261204223521_plan_added on, holds a step that waits.
-- First follow docs/rollbacks/20261207052831_step_runs.md#release-rollback-order, from
-- 20261210084214_legacy_reviewer_runs through 20261204062900_join_wait, then the newer main
-- releases' ways back, ending with 20261204000201_waited_starts before this block.
-- Run each only where recorded and absent from the destination release.
--
-- begin;
-- alter table if exists plan_tasks drop column if exists step_wait_since, drop column if exists step_wait,
--   drop column if exists start_reason;
-- delete from schema_version where version = 20261204000200;
-- commit;
alter table plan_tasks
  add column step_wait text not null default ''
    constraint plan_tasks_step_wait_check check (step_wait in ('', 'agent')),
  add column step_wait_since timestamptz,
  add column start_reason text not null default '';

alter table plan_tasks
  add constraint plan_tasks_step_wait_since_check check ((step_wait = '') = (step_wait_since is null));
