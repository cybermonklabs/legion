-- 20261214085249_suspension_removed.up.sql — no suspension by the operator or the controller,
-- no idle release, and no report of claims nothing will wake.
--
-- The operator and the project's controller no longer suspend one agent: to stop an issue's work,
-- a person or the controller moves the issue to backlog. The daemon's own suspension and a root's
-- exit are the sources left, so the check of claims.suspended_by narrows to them. It also leaves
-- out `released`, which 20261214082524_idle_release_removed takes out, so whichever of the two
-- runs last holds the final set. A claim that records one of the three sources becomes a
-- suspension of the daemon's own, which its phase's next start or task resumes. The pod hold
-- streaks of the deleted hold `unowned_operator_suspended` are deleted, and so is
-- claims.stopped_at, which only the slots reading of a stranded claim read.
--
-- A project moves to this release while paused and starts no running issue, so no other record
-- is converted.
--
-- The way back, run with every daemon stopped before an older release boots, restores the
-- constraint and the column that release writes. The claims this migration moved stay suspended
-- by the daemon, which that release resumes by its own rule.
--
-- begin;
-- alter table claims drop constraint if exists claims_suspended_by_check;
-- alter table claims add constraint claims_suspended_by_check check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'released', 'controller'));
-- alter table claims add column if not exists stopped_at timestamptz;
-- delete from schema_version where version=20261214085249;
-- commit;
update claims set suspended_by = 'daemon' where suspended_by in ('operator', 'controller', 'released');
alter table claims drop constraint if exists claims_suspended_by_check;
alter table claims add constraint claims_suspended_by_check
  check (suspended_by in ('', 'unknown', 'daemon', 'exit'));

delete from pod_holds where reason = 'unowned_operator_suspended';

alter table claims drop column if exists stopped_at;
