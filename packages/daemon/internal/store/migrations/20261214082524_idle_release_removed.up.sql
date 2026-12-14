-- 20261214082524_idle_release_removed.up.sql — no idle release of a pod a claim holds, no backstop.
--
-- The daemon no longer releases an issue pod that a claim holds for idle time, arms no backstop,
-- pairs no wake with a release, and holds no pod for a project pause. This drops the tables only
-- those read: the wakes of released pods (pod_resumes), their message marks before the claim kept
-- its own (pod_wake_marks), the backstops (pod_wake_backstops), the listener's liveness reports
-- (listener_reports), the teardowns that gave up on a release's record (pod_release_give_ups) and
-- the pause's pod holds (project_pause_pod_holds), with the columns of the kept tables that named
-- them. issue_releases, pod_releases and pod_holds stay: the release of a pod no claim owns and the
-- close of a departed child's pod write them.
--
-- A project moves to this release while paused and starts no running issue, so no record is
-- converted. A claim a release stopped is left a plain suspension by the daemon: nothing else would
-- ever start it, and a person's or the controller's status change, or the resume of a pause that
-- stopped it, is what brings it back. The outbox rows of the release's role stop and of a release's
-- resume are deleted, and so is the mark of every idle release in flight, since no executor of
-- this release runs them.
--
-- The way back, run with every daemon stopped before a release that knows the source `released`
-- boots, restores the constraint and the empty tables that release reads. The claims this
-- migration moved stay suspended by the daemon, which that release resumes by its own rule.
--
-- begin;
-- alter table claims drop constraint if exists claims_suspended_by_check;
-- alter table claims add constraint claims_suspended_by_check check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'released', 'controller'));
-- alter table issue_releases add column if not exists wake_row bigint not null default 0, add column if not exists suspended text[] not null default '{}';
-- alter table pod_replacements add column if not exists pause_hold_id bigint;
-- create table if not exists listener_reports (project text primary key, ready_at timestamptz not null);
-- delete from schema_version where version=20261214082524;
-- commit;
--
-- The other tables are not restored by the way back: the release before creates none of them
-- again, so a rollback past this migration runs the down migrations of the ones that made them.
update claims set suspended_by = 'daemon' where suspended_by = 'released';
alter table claims drop constraint if exists claims_suspended_by_check;
alter table claims add constraint claims_suspended_by_check
  check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'controller'));

delete from outbox where kind = 'supervise' and payload->>'op' = 'release';
delete from outbox where kind = 'supervise' and (payload ? 'releaseResume');
delete from issue_releases where kind <> 'unowned';

alter table issue_releases drop column if exists wake_row, drop column if exists suspended;
alter table pod_replacements drop column if exists pause_hold_id;

drop table if exists pod_resumes;
drop table if exists pod_wake_marks;
drop table if exists pod_wake_backstops;
drop table if exists listener_reports;
drop table if exists pod_release_give_ups;
drop table if exists project_pause_pod_holds;
