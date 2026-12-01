-- 20261128145833_plan_step_agent.up.sql — the name of the agent of each step of a plan (record's
-- agents.go and plan.go).
--
-- plan_steps.agent is record.PlanStep.Agent: the name of the step's agent, the last part of its
-- claim token (claim.AgentToken), so the steps of one key share one name and one claim in every
-- task, version and generation of the issue. record.NameAgents gives it before a version's steps
-- are written (workflow's defaultRows and writeVersion), from the issue's earlier rows
-- (record.PlanStepsOf), and nothing else writes it. record's PutPlan writes it, Plan and
-- PlanStepsOf read it, and CarryPlan copies it. A step of the key owner holds none: its agent is the
-- issue's own architect (record.OwnerClaim).
--
-- Every row the table already holds is named by the update below with the name record.NameAgents
-- gives it. A step with no key is named for its role: the release before this one ran each role at
-- most once in a task and refused every key but the owner's, so the role of each of its steps named
-- that step's agent, and every agent keeps the claim it had. A step of the key owner keeps the
-- empty string. A step of any other key is a row a later release wrote before a rollback, whose
-- name the way back below dropped, and it takes the role of the key's first row of its issue by
-- generation, task and place, which is the name NameAgents gives a key with no earlier name: the
-- role of its first step.
--
-- The release before this one boots over the column: its plan_steps reads and writes name each
-- column they touch (record's PutPlan, Plan and CarryPlan), so the column would stand there unread,
-- and every row that release inserts would take the default, the empty string, which names no
-- agent. The drop and the delete below are owed to the roll forward: with the column dropped and
-- the row deleted, store.apply finds no row of this version and runs this file again, which adds the
-- column again and names every row again, as above. A rollback past 20261117034837_issue_plans,
-- which drops plan_steps whole, runs this way back first: its row would otherwise stand after that
-- table is gone, and the roll forward would create plan_steps again with no agent column, which
-- every plan read of this release names.
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped and before the release before starts, through
-- psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1. plan_steps holds the rows of every project that
-- shares the database, and a daemon of this release still running after the drop fails every read
-- and write of a plan.
--
-- begin;
-- alter table plan_steps drop column if exists agent;
-- delete from schema_version where version = 20261128145833;
-- commit;
alter table plan_steps add column agent text not null default '';
update plan_steps s set agent = case when s.agent_key = '' then s.role else
  (select k.role from plan_steps k where k.issue = s.issue and k.agent_key = s.agent_key
    order by k.generation, k.task, k.position limit 1) end
where s.agent_key <> 'owner';
