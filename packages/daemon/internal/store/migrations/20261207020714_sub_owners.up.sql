-- 20261207020714_sub_owners.up.sql — a task that stands at its parts or at its report, the parts
-- whose join GitHub refused, and the claim role of a task's sub-owner.
--
-- plan_tasks.running_kind takes two kinds of place more (record.PlaceParts, record.PlaceReported),
-- each the place of a task whose sub-owner does its work: parts, where the sub-owner writes, gives
-- and watches the tasks that are its parts, and reported, where a task will stand once its
-- sub-owner has reported it, while the join of its parts runs. Nothing moves a task to either yet:
-- no plan whose task names a sub-owner passes register_plan in this release (plan.Supported). A
-- task stands at either at position 0, as at its retro and its merge: plan_tasks_place_check,
-- unchanged, refuses a position from 1 at any kind but step. The check is written whole again, with
-- every kind of 20261117034837_issue_plans, which last wrote it.
-- plan_tasks.parts_conflicts is the id of each part whose join into the task's branch GitHub
-- refused as a conflict (record.PlanTask.PartsConflicts). Nothing writes it yet: the join of a
-- task's parts will. Every task the upgrade finds takes the default, no part, since no release
-- before this one gave a task parts.
--
-- The three checks that name the roles a row may hold take sub-owner (claim.RoleSubOwner), the role
-- of the claim of a task's sub-owner, an agent of its own (plan.SubOwnerAgent): claims_role_check,
-- phases_role_check and issue_releases_role_check, which 20261130141605_deployment_roles wrote last
-- and which refuse it there. Each is written whole again as that migration wrote it, with sub-owner
-- no longer left out: the claims check still takes the controller, the phases check and the idle
-- arm of the releases check still refuse it, and a release of an unowned pod still names no role.
-- Every other check over a column named role takes the word already. Nothing writes a row of role
-- sub-owner yet: no plan with a sub-owner passes register_plan, so no sub-owner starts.
--
-- It writes no outbox check. It depends on 20261117034837, which made plan_tasks and its running
-- kind's check, and on 20261130141605, which wrote the three role checks last; none that sorts
-- above it touches any of them. The way back of 20261117034837 drops plan_tasks, this column and
-- this check with it: a rollback past that migration runs this way back first, which deletes this
-- migration's version row, so the roll-forward runs this file again after that one.
--
-- The release before this one boots without the statements below: its plan_tasks reads and writes
-- name each column they touch (its record's PutPlan, CarryPlan and planTaskColumns), and none names
-- parts_conflicts. It takes no plan whose task names a sub-owner (plan.Supported), so it writes no
-- task at parts or at reported and no row of role sub-owner. This release also lets a notice name
-- the claim it goes to (record.Notice.To), which the release before refuses as a key it does not
-- know; docs/rollbacks/20261207020714_sub_owners.md says to roll back only with no such notice
-- queued.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack), run with every daemon of the database
-- stopped, before the earlier image is pinned, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1,
-- before the way back of any earlier migration. plan_tasks and the role checks hold the rows of
-- every project that shares the database, and the checks and the column are the database's, so
-- every project's daemon on it rolls back too. Each task at parts or at reported stands at no act
-- after it, which the check written again takes: a running one is stopped for the reason 'rolled
-- back below sub-owners', as a stop leaves a task (record's StopTask), and a stopped, done or left
-- one keeps its state and its reason. Then the block writes the running kind's check of
-- 20261117034837 and the three role checks of 20261130141605 again, drops the column and deletes
-- its version row, which is owed to the roll-forward, so that it runs this file again. A row of
-- role sub-owner, which no writer of this release makes, fails the role check written again by its
-- name, and the whole block rolls back. What the way back costs is the place of each task with a
-- sub-owner and the parts whose join conflicted: a task it stopped stays stopped under the release
-- before, which takes no version that names a sub-owner, so its owner gives a version without one,
-- or stops the work.
--
-- begin;
-- update plan_tasks set running_kind = '',
--   stopped_reason = case when state = 'running' then 'rolled back below sub-owners' else stopped_reason end,
--   state = case when state = 'running' then 'stopped' else state end
--   where running_kind in ('parts', 'reported');
-- alter table plan_tasks drop constraint if exists plan_tasks_running_kind_check;
-- alter table plan_tasks add constraint plan_tasks_running_kind_check check (running_kind in ('', 'step', 'retro', 'merge'));
-- alter table plan_tasks drop column if exists parts_conflicts;
-- alter table claims drop constraint claims_role_check;
-- alter table claims add constraint claims_role_check check (role = 'controller' or (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'sub-owner'));
-- alter table phases drop constraint phases_role_check;
-- alter table phases add constraint phases_role_check check (role ~ '^[a-z][a-z0-9-]{0,31}$' and role not in ('controller', 'sub-owner'));
-- alter table issue_releases drop constraint issue_releases_role_check;
-- alter table issue_releases add constraint issue_releases_role_check check ((kind = 'idle' and role ~ '^[a-z][a-z0-9-]{0,31}$' and role not in ('controller', 'sub-owner')) or (kind = 'unowned' and role = ''));
-- delete from schema_version where version = 20261207020714;
-- commit;
alter table plan_tasks drop constraint plan_tasks_running_kind_check,
  add constraint plan_tasks_running_kind_check check (running_kind in ('', 'step', 'retro', 'merge', 'parts', 'reported'));
alter table plan_tasks add column parts_conflicts text[] not null default '{}';
alter table claims drop constraint claims_role_check;
alter table claims add constraint claims_role_check check (
  role = 'controller' or role ~ '^[a-z][a-z0-9-]{0,31}$');
alter table phases drop constraint phases_role_check;
alter table phases add constraint phases_role_check check (
  role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller');
alter table issue_releases drop constraint issue_releases_role_check;
alter table issue_releases add constraint issue_releases_role_check check (
  (kind = 'idle' and role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller')
  or (kind = 'unowned' and role = ''));
