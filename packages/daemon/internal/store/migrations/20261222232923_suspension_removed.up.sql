-- 20261222232923_suspension_removed.up.sql — no suspension by the operator or the controller,
-- no idle release, and no report of claims nothing will wake.
--
-- The operator and the project's controller no longer suspend one agent: to stop an issue's work,
-- a person or the controller moves the issue to backlog. The daemon's own suspension, a root's
-- exit and a project release's stop (`project_release`, which
-- 20261222232925_claim_suspension_removed records before it drops the column) are the sources
-- left, so the check of claims.suspended_by narrows to them, and a claim a project release stopped
-- keeps its source. It also leaves out `released`, which the preceding
-- 20261222232922_idle_release_removed takes out. A claim that records one of the three removed
-- sources becomes a suspension of the daemon's own, which its phase's next start or task resumes.
-- The pod hold
-- streaks of the deleted hold `unowned_operator_suspended` are deleted. claims.stopped_at, which
-- only the slots reading of a stranded claim read, and pod_releases_issue_suspending, the index
-- only the stranded report's read of pod_resumes used, are dropped.
--
-- A project moves to this release while paused and starts no running issue, so no other record
-- is converted.
--
-- The way back, run with every daemon stopped before an older release boots, restores the
-- constraint as 20261222232922 left it, and the column and the index that release reads. It leaves
-- `released` out of the constraint: the way back of 20261222232922, which a rollback runs next,
-- admits it again. The claims this migration moved stay suspended by the daemon, which that
-- release resumes by its own rule.
--
-- begin;
-- alter table claims drop constraint if exists claims_suspended_by_check;
-- alter table claims add constraint claims_suspended_by_check check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'controller', 'project_release'));
-- alter table claims add column if not exists stopped_at timestamptz;
-- create index if not exists pod_releases_issue_suspending on pod_releases (project, issue, id) where roles <> '';
-- delete from schema_version where version=20261222232923;
-- commit;
update claims set suspended_by = 'daemon' where suspended_by in ('operator', 'controller', 'released');
alter table claims drop constraint if exists claims_suspended_by_check;
alter table claims add constraint claims_suspended_by_check
  check (suspended_by in ('', 'unknown', 'daemon', 'exit', 'project_release'));

delete from pod_holds where reason = 'unowned_operator_suspended';

alter table claims drop column if exists stopped_at;
drop index if exists pod_releases_issue_suspending;
