-- 20261220064856_member_agent_waits.up.sql — the wait of a step of a join for its agent, kept at the
-- step's own place.
--
-- A task at a group of joined steps (plan_steps.together) runs each of its steps at once. A step
-- whose agent another step or another task holds waits for that agent at its own place while the
-- others run: the workflow core's wait of a group's member (core/workflow/group.go, waitMember),
-- one await_agent and one start obligation per waiting step. The task itself waits for nothing:
-- plan_tasks.step_wait stays '' while its other steps run, so the running steps stay in the running
-- column. This migration adds
--
--   - plan_member_waits, one row per step of a join that waits for its agent: the task's key
--     (issue, generation, task), the step's position, the moment its wait began (since), the
--     await_agent's id that opened it (agent_wait_effect, the mark by which the loader reads the
--     wait as the core's, as plan_tasks.agent_wait_effect marks a task's own wait), and what its
--     start keeps for after the wait: whether the move that entered the join went back
--     (start_moved_back) and the move's reason (start_reason). A position below 1 and a mark below
--     1 are refused (plan_member_waits_position_check, plan_member_waits_agent_wait_effect_check).
--     A row goes with its task (on delete cascade).
--
-- The record writes a row at the step's wait (record's KeepMemberWait), deletes it when the step's
-- start begins and when the core withdraws the wait (EndMemberWaits), and deletes every row of a
-- task when the task moves or stops (MoveTask, StopTask). A carry carries none, as it carries no
-- task's own agent wait: the start obligation is of the generation that opened it (CarryPlan). The
-- running column leaves a waiting step out, and the agent waiters column lists it at its own place
-- (pods' stepsColumn). No row exists before this migration: no release before it runs a join.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon of the database stopped and before the earlier image is pinned.
-- Use PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1.
-- Run this before 20261220023658_join_return_targets's way back when the rollback requires both,
-- and before the way back that drops plan_tasks.
-- Follow the recorded application order, not migration stamps ("The ways back a rollback runs" in docs/kubernetes.md).
-- plan_member_waits holds every project's rows, so the way back applies to the whole database.
-- It refuses while a row stands, since the release before cannot start a step that waits there: drain
-- the joins' waits first, as the way back of 20261217084907_core_agent_wait drains core-owned waits.
-- Then it drops the table and deletes this migration's version row.
-- Each statement runs again without error, even after 20261117034837's way back drops plan_tasks.
--
-- The release before names no column of this table and reads none of it, so it boots with the
-- table in place and boots after the transaction too. With the table dropped and the row deleted,
-- store.apply runs this file again at the roll forward, which creates the table again, empty.
--
-- begin;
-- do $$ begin
--   if to_regclass('plan_member_waits') is not null then
--     if exists (select 1 from plan_member_waits) then
--       raise exception 'drain the waits of joined steps for their agents before rollback';
--     end if;
--   end if;
-- end $$;
-- drop table if exists plan_member_waits;
-- delete from schema_version where version = 20261220064856;
-- commit;
create table plan_member_waits (
  issue text not null,
  generation bigint not null,
  task text not null,
  position integer not null,
  since timestamptz not null,
  agent_wait_effect bigint not null,
  start_moved_back boolean not null default false,
  start_reason text not null default '',
  primary key (issue, generation, task, position),
  foreign key (issue, generation, task) references plan_tasks (issue, generation, task) on delete cascade,
  constraint plan_member_waits_position_check check (position >= 1),
  constraint plan_member_waits_agent_wait_effect_check check (agent_wait_effect >= 1)
);
