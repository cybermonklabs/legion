-- A run of a step belongs to a generation the issue was admitted at, and admission mints generation
-- 1 before any step starts, so this release writes no run of generation 0. step_starts held
-- `check (generation >= 0)` (20261207052831), so a 0 was representable where this release never
-- writes one, and a settle defect that read a run of generation 0 (the core's endedInStep) could
-- only be shown on a row production never writes. A plan is different: an owner can give a plan
-- before the daemon records its issue, and such a plan is written at generation 0 and waits there for
-- the issue's first step (record/plan.go, api's planOwner), so the plan tables take 0 and refuse only
-- a negative generation.
--
-- A database this release upgrades can hold a run of generation 0: 20261207052831's own upgrade
-- backfills one for a kept run whose record named no generation and whose issue the record no
-- longer held (its coalesce). A check added NOT VALID would leave such a row standing and refuse
-- every write that touches it, an update included, so the daemon's settle could never end it: the
-- fact that settles it is refused, retried and refused again, and its issue stands still. So this
-- migration moves those rows first and then adds each check valid.
--
-- For an issue standing above generation 1, a run of generation 0 is a run of an earlier generation:
-- the daemon reads it as over and ends it (workflow's runOver, a run of another generation than its
-- issue's). This migration gives each such run generation 1, the first an admission mints, and so
-- the lowest generation that is a run's own; for that issue the run is still of an earlier
-- generation, so it stays as it is, open or ended, and the daemon's settle ends an open one. Where
-- the record holds the run's issue at generation 1 or 0, generation 1 is the issue's own or above
-- it, and where it holds no issue of the run nothing reads it as over; there the migration ends an
-- open run itself, so that no run reads as work in flight that no agent holds. A row the move would
-- write over -- the same issue, task, kind, place and count of starts already standing at generation
-- 1 -- is deleted instead: the row at generation 1 is the one the record reads.
--
-- Then step_starts' check becomes `check (generation >= 1)` and issue_plans, plan_tasks and
-- plan_steps take `check (generation >= 0)`, each added NOT VALID and validated in the same
-- transaction, so each is a validated check over every row: the move leaves no run below 1, and no
-- writer of any release has written a plan below 0. A validated check refuses the row that caused
-- the settle to retry, rather than leaving it where no writer can touch it.
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack), run with the daemon stopped. It puts the release before's check
-- (generation >= 0) back on step_starts only where this release's check (generation >= 1) stands,
-- and drops each plan table's check where it stands, so it can run twice before a roll forward: a
-- second run, or a run after 20261207052831's way back has dropped step_starts.generation with its
-- check, changes nothing. Last, it deletes the row schema_version records for this migration.
-- What the way back costs is the generation of each run this migration moved: it reads 1, not 0,
-- and each open run the migration ended reads ended. The release before reads an ended run as no
-- work, and reads a moved run of an issue standing above generation 1 as the run of an earlier
-- generation, as before; a roll forward moves nothing again.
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
delete from step_starts a where a.generation = 0
  and exists (select 1 from step_starts b where b.issue = a.issue and b.generation = 1 and b.task = a.task
    and b.kind = a.kind and b.place = a.place and b.starts = a.starts);

update step_starts s set generation = 1,
  run = case when s.run = 'open' and coalesce((select i.generation from issues i where i.key = s.issue), 0) <= 1
    then 'ended' else s.run end
  where s.generation = 0;

alter table step_starts drop constraint step_starts_generation_check,
  add constraint step_starts_generation_check check (generation >= 1) not valid;
alter table step_starts validate constraint step_starts_generation_check;
alter table issue_plans add constraint issue_plans_generation_check check (generation >= 0) not valid;
alter table issue_plans validate constraint issue_plans_generation_check;
alter table plan_tasks add constraint plan_tasks_generation_check check (generation >= 0) not valid;
alter table plan_tasks validate constraint plan_tasks_generation_check;
alter table plan_steps add constraint plan_steps_generation_check check (generation >= 0) not valid;
alter table plan_steps validate constraint plan_steps_generation_check;
