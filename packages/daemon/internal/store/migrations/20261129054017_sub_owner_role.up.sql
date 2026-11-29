-- 20261129054017_sub_owner_role.up.sql — each check of the store that lists roles takes the role
-- sub-owner (dispatch://INFRA-4117, part D).
--
-- A task whose block names a sub-owner gets an agent of its own, whose claim's role is sub-owner
-- (claim.RoleSubOwner; dispatch://INFRA-6501/spec, R4). Three checks list the roles a row may
-- name, and each is written whole again with sub-owner added to every role it names:
-- claims_role_check, which 0032_controller_claim last wrote; phases_role_check, which 0004_record
-- made under the name PostgreSQL gives a column's check; and issue_releases_role_check, which
-- 20261111001612_issue_release_kind last wrote, whose arm of an idle release takes it and whose arm
-- of a release that suspends no role still takes the empty role alone. Every other check over a
-- column named role takes the word already: plan_steps_role_check (20261117034837_issue_plans)
-- takes a role's word, and the role checks of project_pause_stops (20261115194357_project_pause)
-- and idle_release_declines (20261123050533_idle_release_keeps_no_workspace) take any word but the
-- empty one. Nothing writes a row of role sub-owner yet: no plan whose task names a sub-owner
-- passes register_plan in this release (plan.Supported), and this release spells no claim token of
-- a sub-owner (claim.NewToken refuses the role).
--
-- It carries no way back. The release before writes no row of role sub-owner, and a check that
-- takes one role more refuses no row it writes, so it boots with the checks as this migration
-- leaves them, and a rollback leaves them standing. A roll-forward finds this migration's version
-- row and runs nothing again, and the checks already take the role.
alter table claims drop constraint claims_role_check,
  add constraint claims_role_check check (role in (
    'architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger', 'controller', 'sub-owner'));
alter table phases drop constraint phases_role_check,
  add constraint phases_role_check check (role in (
    'architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger', 'sub-owner'));
alter table issue_releases drop constraint issue_releases_role_check,
  add constraint issue_releases_role_check check (
    (kind = 'idle' and role in ('architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger', 'sub-owner'))
    or (kind = 'unowned' and role = ''));
