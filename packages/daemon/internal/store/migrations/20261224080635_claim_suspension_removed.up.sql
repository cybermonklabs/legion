-- 20261224080635_claim_suspension_removed.up.sql — no claim is suspended.
--
-- No stored state keeps an agent stopped, and no row may hold a state this release's code does not
-- have. So every claim a database holds suspended, whatever recorded it (an operator, the
-- controller, the idle release, the daemon, a root's exit, or none known), is released: queued,
-- with no process recorded, since its pod and its process are gone. Its recorded session is kept,
-- as the daemon's own end of a session keeps it, so the next start resumes it. The migration
-- writes nothing else: the claim's machine retires the phase task the suspension left on it at its
-- first decision (supervise's endRetiresOf), and the boot starts every queued owner of an open step
-- in a running tree on its step's work (workflow's queuedPhaseOwners). claims.suspended_by (who
-- suspended it) and claims.step_suspended (whether a step's preparation suspended it) are dropped,
-- and the check of claims.state no longer admits `suspended`. The supervise outbox op that ends a
-- session is named for what it does: a pending row of the op `suspend` is renamed `end_session`,
-- so no reader accepts two names. A start the release before queued to wake a tree root's
-- architect its own exit suspended carries the mark `exitWake`, a field this release's code has no
-- more and its strict decoding of the row refuses: the mark is taken off and the start kept, since
-- it is the start of the root architect that this release's own wake of an ended session queues,
-- and its task, that the architect's own exit ended its session and this message starts it again,
-- stays true. A claim a project release stopped (`project_release`, 20261221094715_project_release)
-- is queued too, and its token is first copied into claims_release_stopped_from_suspension, since
-- the next boot starts such a claim again: 20261224080640_claims_release_stopped marks each of
-- them claims.release_stopped and drops the table.
-- The way back, run with every daemon stopped before an older release boots, restores both columns
-- with their defaults and checks, and the check of claims.state as it stood, and names a pending
-- `end_session` row `suspend` again. A claim the table names that is queued is suspended by
-- `project_release` again, which the release before's boot starts, and so is one the way back of
-- 20261224080638_claims_over, which runs before this one, made retired as over (its issue left the
-- workflow), since the release before's boot starts such a claim too where its issue still runs
-- it; the table is then dropped. The other claims this migration released stay queued with no
-- process, which the release before starts by its own rules; a start whose `exitWake` this
-- migration took off is a plain start of its architect to that release, which starts the queued
-- claim, so the way back puts no mark back.
--
-- begin;
-- alter table claims drop constraint if exists claims_state_check;
-- alter table claims add constraint claims_state_check check (state in ('queued', 'launch_uncertain', 'launching', 'shim_connected', 'registered', 'ready', 'working', 'idle', 'suspended', 'failed', 'retired'));
-- alter table claims add column if not exists suspended_by text not null default '';
-- alter table claims drop constraint if exists claims_suspended_by_check;
-- alter table claims add constraint claims_suspended_by_check check (suspended_by in ('', 'unknown', 'daemon', 'exit', 'project_release'));
-- alter table claims add column if not exists step_suspended boolean not null default false;
-- create table if not exists claims_release_stopped_from_suspension (token text primary key);
-- update claims set state = 'suspended', suspended_by = 'project_release'
--   where state in ('queued', 'retired') and token in (select token from claims_release_stopped_from_suspension);
-- drop table if exists claims_release_stopped_from_suspension;
-- update outbox set payload = jsonb_set(payload, '{op}', '"suspend"') where kind = 'supervise' and payload->>'op' = 'end_session';
-- update outbox set payload = payload - 'cutsTurn' where kind = 'supervise' and payload ? 'cutsTurn';
-- delete from schema_version where version = 20261224080635;
-- commit;
create table claims_release_stopped_from_suspension (token text primary key);
insert into claims_release_stopped_from_suspension (token)
  select token from claims where state = 'suspended' and suspended_by = 'project_release';
update claims set state = 'queued', locator = null where state = 'suspended';
update outbox set payload = jsonb_set(payload, '{op}', '"end_session"') where kind = 'supervise' and payload->>'op' = 'suspend';
update outbox set payload = payload - 'exitWake' where kind = 'supervise' and payload ? 'exitWake';
alter table claims drop column if exists suspended_by;
alter table claims drop column if exists step_suspended;
alter table claims drop constraint if exists claims_state_check;
alter table claims add constraint claims_state_check check (state in (
  'queued', 'launch_uncertain', 'launching', 'shim_connected', 'registered', 'ready',
  'working', 'idle', 'failed', 'retired'));
