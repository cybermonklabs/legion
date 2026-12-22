-- 20261222060122_plan_needs_recorded.up.sql — a plan version stored before intake recorded the
-- needs of a plan's tasks is marked once, and only a marked version is held for its unrecorded needs.
--
-- A plan of several tasks that each merge by itself is taken now, so two or more task rows with
-- every needs array empty are a plan intake takes and runs. The release before held every stored
-- version of that shape (record.HoldPlanSinks, plan-sinks), since intake then refused it, and such
-- rows could only be a version written before needs were recorded (plan_tasks.needs defaults to
-- '{}'). This file marks exactly those, once: issue_plans.needs_unrecorded is true on each version
-- in force of its generation (the highest version) with two or more task rows, all with empty
-- needs and no sub-owner metadata, outside parts-only workflows. Sub-owner and parts-only plans
-- could already contain several tasks whose needs were intentionally empty. New writes default
-- to false (PutPlan), a carry copies the mark (CarryPlan), and the hold reads the mark alone
-- (record.StoredPlan.NeedsUnrecorded), so a marked version stays held until its architect registers
-- a new version, and a version taken after the upgrade is never held.
--
-- An issue held for plan-sinks whose plan in force is not marked, a copy an older release left
-- that no rule of this one holds, stands where its hold came from again: phase takes held_from, and
-- the trigger issues_hold_reason_follows_hold clears hold_reason with held_from. No other hold is
-- touched.
--
-- Way back, with every daemon sharing this database stopped: the release before holds by the shape,
-- so it holds again each issue whose plan in force has two or more tasks with no needs, a plan this
-- release took of independent tasks among them, until a version with a needed task ends that hold;
-- it names no needs_unrecorded column. The way back drops the column and deletes this migration's
-- row; each statement runs again with no error where the column or the table is gone. A hold this
-- file ended is not put back: the release before derives it again at its next write of the issue.
--
-- begin;
-- alter table if exists issue_plans drop column if exists needs_unrecorded;
-- delete from schema_version where version = 20261222060122;
-- commit;
alter table issue_plans add column needs_unrecorded boolean not null default false;

update issue_plans p set needs_unrecorded = true
where p.version = (select max(n.version) from issue_plans n where n.issue = p.issue and n.generation = p.generation)
  and not p.parts_only
  and (select count(*) from plan_tasks t where t.issue = p.issue and t.generation = p.generation) >= 2
  and not exists (select 1 from plan_tasks t where t.issue = p.issue and t.generation = p.generation
    and (cardinality(t.needs) > 0 or t.owner <> '' or t.part_of <> ''));

update issues i set phase = i.held_from, held_from = null
where i.phase = 'held' and i.hold_reason = 'plan-sinks' and i.held_from is not null
  and not exists (select 1 from issue_plans p where p.issue = i.key and p.generation = i.generation and p.needs_unrecorded
    and p.version = (select max(n.version) from issue_plans n where n.issue = p.issue and n.generation = p.generation));
