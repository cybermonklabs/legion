-- A run of a step belongs to a generation the issue was admitted at, and admission mints generation
-- 1 before any step starts, so this release writes no run of generation 0. step_starts held
-- `check (generation >= 0)` (20261207052831), so a 0 was representable where this release never
-- writes one, and a settle defect that read a run of generation 0 (the core's endedInStep) could
-- only be shown on a row production never writes. A plan is different: an owner can give a plan
-- before the daemon records its issue, and such a plan is written at generation 0 and waits there for
-- the issue's first step (record/plan.go, api's planOwner), so the plan tables take 0 and refuse only
-- a negative generation.
--
-- This replaces step_starts' check with `check (generation >= 1)` and adds `check (generation >= 0)`
-- to issue_plans, plan_tasks and plan_steps, each NOT VALID: a check added valid reads every row of
-- its table under the migration's ACCESS EXCLUSIVE lock at boot, and 20261207052831's upgrade could
-- backfill a run of an issue the record no longer held at generation 0 (its kept rows' coalesce),
-- which a valid check would refuse and so fail the boot. NOT VALID refuses every row written from
-- here on, an update of a row already there included, and reads none of the rows already there:
-- the daemon could neither change nor end a run of generation 0 that an upgrade backfilled. Leaving
-- the old rows unchecked costs nothing: each project boots this engine on a fresh database at its
-- cutover (plan p-cutover step 3), so a production database of this engine holds no row older than
-- this check.
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack), run with the daemon stopped. It puts the release before's check
-- (generation >= 0) back on step_starts only where this release's check (generation >= 1) stands,
-- and drops each plan table's check where it stands, so it can run twice before a roll forward: a
-- second run, or a run after 20261207052831's way back has dropped step_starts.generation with its
-- check, changes nothing. Last, it deletes the row schema_version records for this migration.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from pg_constraint where conrelid = 'step_starts'::regclass
--       and conname = 'step_starts_generation_check' and pg_get_constraintdef(oid) like 'CHECK ((generation >= 1))%') then
--     alter table step_starts drop constraint step_starts_generation_check,
--       add constraint step_starts_generation_check check (generation >= 0);
--   end if;
-- end $$;
-- alter table issue_plans drop constraint if exists issue_plans_generation_check;
-- alter table plan_tasks drop constraint if exists plan_tasks_generation_check;
-- alter table plan_steps drop constraint if exists plan_steps_generation_check;
-- delete from schema_version where version = 20261215102522;
-- commit;
alter table step_starts drop constraint step_starts_generation_check,
  add constraint step_starts_generation_check check (generation >= 1) not valid;
alter table issue_plans add constraint issue_plans_generation_check check (generation >= 0) not valid;
alter table plan_tasks add constraint plan_tasks_generation_check check (generation >= 0) not valid;
alter table plan_steps add constraint plan_steps_generation_check check (generation >= 0) not valid;
