-- 20261222232922_idle_release_removed.up.sql — no idle release of a pod a claim holds, no backstop.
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
-- converted. A claim a release stopped is left a plain suspension by the daemon. The outbox rows of
-- the release's role stop are deleted, since no executor of this release runs them. A cancelled
-- release's resume of a claim it stopped loses its mark `releaseResume`, which this release
-- neither writes nor decodes, and stays the plain start that is that claim's one wake. The mark of
-- an idle release in flight is deleted where its teardown neither committed
-- (issue_releases.committed) nor recorded the release (no pod_releases row names it): that
-- release took no pod, so every row it queued (its workspace check, its role stops and its
-- teardown, each of the issue with an id from its first_row to its last_row) is deleted with it,
-- and nothing holds the issue's starts behind it; a row of another kind that took an id in that
-- range is no row of the release and stays. Each claim it stopped that still stands suspended by
-- it (named in issue_releases.suspended, `released`) is given one start, the start that release's
-- own resume would have been, unless a start of that claim is queued already: op start on the
-- issue's tree and the claim's role, the claim named where it is not the role's own token, at the
-- issue's start generation (claim.StartGeneration: the tree's run for the tree's architect, the
-- issue's generation for every other role). The tree is the issue's, not the claim's: a claim can
-- still name a tree its issue left, which the start re-points, and the start executor refuses a
-- start whose tree is not its issue's. It brings the role back where it stands, and the pause holds
-- it until its resume.
-- A mark whose teardown committed or recorded the release is kept, with its queued teardown row,
-- and gives no start: the runtime may have taken the pod already, and this release's teardown
-- (internal/daemon's releaseIssue), which acts on such a mark whatever rule wrote it, finishes the
-- release, records it once and clears the mark, while every start of the issue waits for it
-- (record's outboxInOrder); the claims it stopped come back in the pod that replaces it. A waiting
-- workspace check loses its all-heads member, which this release neither makes nor decodes, and
-- runs as the ordinary read. A queued teardown loses the scope and the confirmation of the read
-- its check made (readScope, readConfirmed), which this release neither writes nor decodes. A
-- claim a project release stopped (`project_release`, 20261221094715_project_release) keeps that
-- source, which 20261222232925_claim_suspension_removed records before it drops the column.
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
-- runs this file again. It puts back no readScope or readConfirmed: the release before reads both
-- as optional. pod_wake_marks stays gone: 20261105183200 dropped it, and nothing
-- since reads it. The rows this deleted, and the claims it moved to the daemon's suspension, do not
-- come back: that release resumes a claim the daemon suspended by its own rule. The starts this
-- queued, and the resumes it took the mark off, stay as plain starts, which that release runs. A
-- mark this kept stands with no wake row and no suspended claims, the columns' defaults, and that
-- release's teardown, which acts on a committed or recorded mark first, finishes it. Each
-- statement runs again with no error.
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
-- do $restore_tree_fence$
-- declare
--   fenced text;
-- begin
--   if to_regprocedure('legion_tree_fence()') is not null then
--     foreach fenced in array array['pod_release_give_ups', 'pod_resumes', 'pod_wake_backstops', 'project_pause_pod_holds'] loop
--       execute format('create or replace trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(''issue'', ''issue'')',
--         fenced || '_tree_fence', fenced);
--     end loop;
--     create or replace trigger listener_reports_tree_fence after insert or update or delete on listener_reports
--       for each row execute function legion_tree_fence('exclusive');
--     create or replace trigger listener_reports_truncate_fence before truncate on listener_reports
--       for each statement execute function legion_tree_fence();
--     foreach fenced in array array['pod_release_give_ups', 'pod_resumes', 'pod_wake_backstops', 'project_pause_pod_holds'] loop
--       execute format('create or replace trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
--         fenced || '_truncate_fence', fenced);
--     end loop;
--   end if;
-- end $restore_tree_fence$;
-- delete from schema_version where version = 20261222232922;
-- commit;
delete from outbox o using issue_releases m
  where o.issue = m.issue and o.id between m.first_row and m.last_row
  and (o.kind in ('issue_bundle', 'issue_release') or (o.kind = 'supervise' and o.payload->>'op' = 'release'))
  and m.kind <> 'unowned' and not m.committed
  and not exists (select 1 from pod_releases p where p.issue_release_id = m.id);
update outbox set payload = payload - 'releaseResume' where kind = 'supervise' and (payload ? 'releaseResume');
insert into outbox (kind, issue, payload, attempts, next_at, last_error)
  select 'supervise', c.issue,
    jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', i.tree, 'role', c.role,
      'claim', nullif(c.token, 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role),
      'generation', case when c.role = 'architect' and c.issue = i.tree and coalesce(i.tree_generation, 0) <> 0
        then i.tree_generation else i.generation end)),
    0, now(), ''
  from issue_releases m
  join claims c on c.issue = m.issue and c.token = any(m.suspended)
  join issues i on i.key = c.issue
  where m.kind <> 'unowned' and not m.committed
  and not exists (select 1 from pod_releases p where p.issue_release_id = m.id)
  and c.state = 'suspended' and c.suspended_by = 'released'
  and not exists (select 1 from outbox o where o.issue = c.issue and o.kind = 'supervise'
    and o.payload->>'op' = 'start' and o.payload->>'role' = c.role
    and coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token)
  order by c.issue, c.token;
update claims set suspended_by = 'daemon' where suspended_by = 'released';
alter table claims drop constraint if exists claims_suspended_by_check;
alter table claims add constraint claims_suspended_by_check
  check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'controller', 'project_release'));

delete from outbox where kind = 'supervise' and payload->>'op' = 'release';
update outbox set payload = payload - 'allHeads' where kind = 'issue_bundle' and (payload ? 'allHeads');
update outbox set payload = payload - 'readScope' - 'readConfirmed' where kind = 'issue_release' and (payload ? 'readScope' or payload ? 'readConfirmed');
delete from issue_releases m where m.kind <> 'unowned' and not m.committed
  and not exists (select 1 from pod_releases p where p.issue_release_id = m.id);

alter table issue_releases drop column if exists wake_row, drop column if exists suspended;
alter table pod_replacements drop column if exists pause_hold_id;

drop table if exists pod_resumes;
drop table if exists pod_wake_marks;
drop table if exists pod_wake_backstops;
drop table if exists listener_reports;
drop table if exists pod_release_give_ups;
drop table if exists project_pause_pod_holds;
