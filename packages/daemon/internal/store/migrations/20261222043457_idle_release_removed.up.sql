-- 20261222043457_idle_release_removed.up.sql — no idle release of a pod a claim holds, no backstop.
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
-- this release runs them. A waiting workspace check loses its all-heads member, which this release
-- neither makes nor decodes, and runs as the ordinary read. A claim a project release stopped
-- (`project_release`, 20261221094715_project_release) keeps that source, which
-- 20261222043500_claim_suspension_removed records before it drops the column.
--
-- The release before reads and writes every table and column this drops, and the ways back of the
-- migrations under this one read some of them (20261208231848_step_run_waits rewrites pod_resumes'
-- kinds), so a rollback past this migration runs its way back first, the last paragraph of this
-- header (migrations.WayBack), with every daemon of the database stopped. It restores the
-- constraint that admits the source `released`, makes each dropped table again, empty and in the
-- shape the release before reads (pod_resumes with its clock trigger, its indexes, main's
-- pod_resumes_woken_claim among them (20261215160039_pod_resumes_woken_claim), and its pause
-- key; pod_wake_backstops; pod_release_give_ups; project_pause_pod_holds; listener_reports), puts
-- back the write fence's two triggers on each where the fence stands
-- (20261222035058_tree_fence: <table>_tree_fence and <table>_truncate_fence), adds the dropped
-- columns back with their defaults, and deletes this migration's version row, so a roll forward
-- runs this file again. pod_wake_marks stays gone: 20261105183200 dropped it, and nothing since
-- reads it. The rows this deleted, and the claims it moved to the daemon's suspension, do not come
-- back: that release resumes a claim the daemon suspended by its own rule. Each statement runs
-- again with no error.
--
-- begin;
-- alter table claims drop constraint if exists claims_suspended_by_check;
-- alter table claims add constraint claims_suspended_by_check check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'released', 'controller', 'project_release'));
-- alter table issue_releases add column if not exists wake_row bigint not null default 0, add column if not exists suspended text[] not null default '{}';
-- alter table pod_replacements add column if not exists pause_hold_id bigint;
-- create table if not exists listener_reports (project text primary key, ready_at timestamptz not null);
-- create table if not exists pod_resumes (
--   id bigserial primary key,
--   release_id bigint not null default 0,
--   project text not null,
--   issue text not null,
--   role text not null,
--   kind text not null,
--   at timestamptz not null,
--   pod_ready_at timestamptz,
--   first_turn_at timestamptz,
--   stuck boolean not null default false,
--   closed_at timestamptz,
--   seen_release bigint not null default 0,
--   clock_at timestamptz not null,
--   pause_id bigint references project_pauses (id),
--   queued boolean not null default false,
--   claim text not null,
--   constraint pod_resumes_claim_check check (claim <> ''),
--   constraint pod_resumes_held_wake_pairs_with_no_release check (pause_id is null or release_id = 0));
-- create index if not exists pod_resumes_project_at on pod_resumes (project, at desc);
-- create unique index if not exists pod_resumes_one_open_per_claim on pod_resumes (project, issue, claim) where first_turn_at is null and closed_at is null;
-- create index if not exists pod_resumes_pause on pod_resumes (pause_id) where pause_id is not null;
-- create index if not exists pause_resumes_issue on pod_resumes (project, issue) where pause_id is not null;
-- create index if not exists pause_resumes_late on pod_resumes (project, clock_at) where pause_id is not null;
-- create index if not exists pod_resumes_woken_claim on pod_resumes (project, issue, claim) where closed_at is null;
-- create or replace function pod_resumes_clock_from_at() returns trigger language plpgsql as $$
-- begin
--   if new.clock_at is null then
--     new.clock_at := new.at;
--   end if;
--   return new;
-- end $$;
-- drop trigger if exists pod_resumes_clock_from_at on pod_resumes;
-- create trigger pod_resumes_clock_from_at before insert on pod_resumes for each row execute function pod_resumes_clock_from_at();
-- create table if not exists pod_wake_backstops (
--   id bigserial primary key,
--   project text not null,
--   issue text not null,
--   role text not null,
--   release_id bigint not null default 0,
--   due_at timestamptz not null,
--   fired boolean not null default false,
--   armed_at timestamptz not null default now(),
--   claim text not null default '');
-- create index if not exists pod_wake_backstops_due on pod_wake_backstops (project, due_at) where not fired;
-- create unique index if not exists pod_wake_backstops_open_claim on pod_wake_backstops (project, issue, role, claim) where not fired;
-- create table if not exists pod_release_give_ups (
--   id bigserial primary key,
--   project text not null,
--   issue text not null,
--   issue_release_id bigint not null unique,
--   at timestamptz not null);
-- create index if not exists pod_release_give_ups_project_issue on pod_release_give_ups (project, issue);
-- create table if not exists project_pause_pod_holds (
--   id bigserial primary key,
--   pause_id bigint not null,
--   project text not null,
--   issue text not null check (issue ~ '^[A-Z][A-Z0-9]*-[0-9]+$'),
--   held_at timestamptz not null,
--   ended_at timestamptz,
--   ended_why text check (ended_why in ('resumed', 'ready', 'deleted')),
--   constraint project_pause_pod_holds_end_has_its_why check ((ended_at is null) = (ended_why is null)),
--   constraint project_pause_pod_holds_pause_id_project_fkey foreign key (pause_id, project) references project_pauses (id, project));
-- create unique index if not exists project_pause_pod_holds_one_open on project_pause_pod_holds (project, issue) where ended_at is null;
-- create index if not exists pause_holds_pause_issue on project_pause_pod_holds (pause_id, issue);
-- create index if not exists pause_holds_recent_end on project_pause_pod_holds (project, ended_at) where ended_at is not null;
-- do $$ begin
--   if to_regprocedure('legion_tree_fence()') is not null then
--     create or replace trigger pod_resumes_tree_fence after insert or update or delete on pod_resumes for each row execute function legion_tree_fence('issue', 'issue');
--     create or replace trigger pod_resumes_truncate_fence before truncate on pod_resumes for each statement execute function legion_tree_fence();
--     create or replace trigger pod_wake_backstops_tree_fence after insert or update or delete on pod_wake_backstops for each row execute function legion_tree_fence('issue', 'issue');
--     create or replace trigger pod_wake_backstops_truncate_fence before truncate on pod_wake_backstops for each statement execute function legion_tree_fence();
--     create or replace trigger pod_release_give_ups_tree_fence after insert or update or delete on pod_release_give_ups for each row execute function legion_tree_fence('issue', 'issue');
--     create or replace trigger pod_release_give_ups_truncate_fence before truncate on pod_release_give_ups for each statement execute function legion_tree_fence();
--     create or replace trigger project_pause_pod_holds_tree_fence after insert or update or delete on project_pause_pod_holds for each row execute function legion_tree_fence('issue', 'issue');
--     create or replace trigger project_pause_pod_holds_truncate_fence before truncate on project_pause_pod_holds for each statement execute function legion_tree_fence();
--     create or replace trigger listener_reports_tree_fence after insert or update or delete on listener_reports for each row execute function legion_tree_fence('exclusive');
--     create or replace trigger listener_reports_truncate_fence before truncate on listener_reports for each statement execute function legion_tree_fence();
--   end if;
-- end $$;
-- delete from schema_version where version = 20261222043457;
-- commit;
update claims set suspended_by = 'daemon' where suspended_by = 'released';
alter table claims drop constraint if exists claims_suspended_by_check;
alter table claims add constraint claims_suspended_by_check
  check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'controller', 'project_release'));

delete from outbox where kind = 'supervise' and payload->>'op' = 'release';
delete from outbox where kind = 'supervise' and (payload ? 'releaseResume');
update outbox set payload = payload - 'allHeads' where kind = 'issue_bundle' and (payload ? 'allHeads');
delete from issue_releases where kind <> 'unowned';

alter table issue_releases drop column if exists wake_row, drop column if exists suspended;
alter table pod_replacements drop column if exists pause_hold_id;

drop table if exists pod_resumes;
drop table if exists pod_wake_marks;
drop table if exists pod_wake_backstops;
drop table if exists listener_reports;
drop table if exists pod_release_give_ups;
drop table if exists project_pause_pod_holds;
