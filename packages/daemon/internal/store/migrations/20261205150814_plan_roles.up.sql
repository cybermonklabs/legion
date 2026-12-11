-- 20261205150814_plan_roles.up.sql — the roles an owner's plan defines and per-agent review heads.
--
-- plan_roles holds each role a plan defines with a role block, for an issue at a generation: its
-- name (the block's id), the version of the plan that wrote it, its type, its model ('' for the
-- default model) and its prompt, the block's body. Each version given writes its roles over the
-- earlier version's (record.Postgres.PutPlanRoles), so the rows of a generation are the roles of
-- the version in force, and the carry of a plan to a new generation copies them
-- (CarryPlan). The delete of a version deletes the roles it wrote, by the cascade from
-- issue_plans. A launch reads a role from here (PlanRoleOf) rather than from Dispatch, so it waits
-- on no read of the plan document. A role's name is lower case and at most 32 characters, the name
-- a step of a task can write.
--
-- phases.reviewed_heads keeps each normalized worker claim's reviewed head and review entry as a
-- JSON object on the place it reviewed (record.PhaseRow.Reviews). A new generation clears the map
-- beside reviewed_head; entry resolves the entering agent's own head within its task and role.
-- Existing rows start with an empty map. Go folds their reviewed_head under the stored worker at
-- its stored entry when first touched, without inventing displaced agents' history.
--
-- The release before names no plan_roles table and refuses a plan that defines a role. Its
-- phases reads and writes name every column, so the extra defaulted column does not stop it
-- booting, but it would not clear reviewed_heads with a new generation. The way back must drop
-- the column before that release runs. Roll-forward recreates an empty map; the current owner's
-- reviewed_head survives through the legacy fallback, but displaced agents' heads are lost.
--
-- The way back below drops the table, so a rollback takes away every role a plan defines. At its
-- boot, the release before stops each task that still has a step of such a role to run. The
-- reason it gives is "step <n> names the role <role>, which the deployment no longer defines".
-- Four kinds of task are not stopped at boot. A task whose plan role has the name of a role of the
-- deployment is not stopped. The release before runs the deployment's role in its place. A root
-- that waits on a person before its first step is not stopped at boot. It is stopped when it
-- moves into that step. A parent that waits in awaiting_children is not stopped at boot either,
-- since no stop can stand there: the boot logs its task and passes it over. It is stopped when its
-- return out of awaiting_children moves its task onto a step of such a role, or at its later move
-- onto one. A task of an issue that stands out of the workflow at the boot, in triage, icebox or
-- backlog, is not stopped at boot. It is stopped when it moves onto a step of such a role once the
-- issue is back in the workflow. After the roll forward, the owner of each stopped task gives a
-- new version of its plan. Only a later version can change the stopped task.
-- The version in force given again is answered taken and may add its giver, but changes no
-- task or role, so the task stays stopped.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with the daemon stopped and before the earlier image is
-- pinned, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1. Where the
-- rollback crosses this release and 20261205150818_merge_forward_own, run merge-forward own's
-- way back first, then this one, before the earlier releases' ways back regardless of their
-- migration stamps. Keep those other ways back in their recorded application order
-- ("The ways back a rollback runs" in docs/kubernetes.md). This table's foreign key stands on
-- issue_plans, so this way back must run before the issue plans' tables are dropped. As
-- docs/rollbacks/20261205150814_plan_roles.md says, the operator removes the models key from
-- legion.yaml before the way back, since the release before refuses a file that sets it.
--
-- begin;
-- drop table if exists plan_roles;
-- alter table phases drop column if exists reviewed_heads;
-- delete from schema_version where version = 20261205150814;
-- commit;
create table plan_roles (
  issue text not null,
  generation bigint not null,
  role text not null constraint plan_roles_role_check check (role ~ '^[a-z][a-z0-9-]{0,31}$'),
  plan_version integer not null,
  type text not null,
  model text not null default '',
  prompt text not null,
  primary key (issue, generation, role),
  foreign key (issue, generation, plan_version) references issue_plans (issue, generation, version) on delete cascade
);

alter table phases add column reviewed_heads jsonb not null default '{}'::jsonb
  constraint phases_reviewed_heads_object check (jsonb_typeof(reviewed_heads) = 'object');
