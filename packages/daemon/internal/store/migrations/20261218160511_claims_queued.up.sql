-- 20261218160511_claims_queued.up.sql — no claim is stored retired or launch_uncertain, and a live
-- read tells an over claim by its issue.
--
-- The claim words of INFRA-3570 (amendment v10 R42: of each session the daemon knows only that it
-- is starting, running or failed to start) took the retired and launch_uncertain states out of the
-- daemon. A claim whose session ended is queued with its session kept, and still holds its role;
-- a launch whose outcome a restart did not see is launching, which the boot releases as an
-- unfinished launch. This migration brings the stored rows to those words:
--
-- - each retired claim is queued, with no locator: a retired claim recorded no process;
-- - each launch_uncertain claim is launching;
-- - claims_state_check names neither state again.
--
-- A live read named the claims that are not retired, through the generated column retired and the
-- partial index claims_live (20261205105245_claims_reads). A claim is over once it is queued and
-- its issue has left the workflow for good (done, triage or icebox): what the desired state can no
-- longer want of it. So retired goes, and queued takes its place: a stored generated column that
-- says state = 'queued', which changes only when a session starts or ends, never on a turn's write,
-- so each turn's write stays HOT where its page has room. claims_live is made again on
-- (project, tree) where not queued, and the live reads add the queued claims whose issue stands in
-- the workflow, or that have no issue (the project's controller), through issues (store.LiveClaims).
--
-- The rewrite of claims runs in this migration's transaction under the daemon's migration lock, as
-- 20261205105245_claims_reads's did, and ends by analyzing claims so that the planner has the new
-- column's statistics from the first sweep.
--
-- Run the way back with every daemon sharing the database stopped, in its place among the ways back
-- the store's recorded application order determines ("The ways back a rollback runs" in
-- docs/kubernetes.md). It makes retired again each queued claim of an issue out of the workflow,
-- the claims the release before reads as over, and puts back retired and claims_live as that release
-- made them. A launch this migration made launching stays launching, which the release before boots
-- as a launch under way.
--
-- begin;
-- drop index if exists claims_live;
-- alter table claims drop column if exists queued;
-- alter table claims drop constraint if exists claims_state_check;
-- alter table claims add constraint claims_state_check check (state in (
--   'queued', 'launch_uncertain', 'launching', 'shim_connected', 'registered', 'ready',
--   'working', 'idle', 'failed', 'retired'));
-- update claims set state = 'retired', locator = null where state = 'queued' and issue <> ''
--   and exists (select 1 from issues i where i.key = claims.issue and i.status in ('triage', 'icebox', 'done'));
-- alter table claims add column retired boolean generated always as (state = 'retired') stored;
-- create index claims_live on claims (project, tree) where not retired;
-- analyze claims;
-- delete from schema_version where version = 20261218160511;
-- commit;
update claims set state = 'queued', locator = null where state = 'retired';
update claims set state = 'launching' where state = 'launch_uncertain';
alter table claims drop constraint if exists claims_state_check;
alter table claims add constraint claims_state_check check (state in (
  'queued', 'launching', 'shim_connected', 'registered', 'ready', 'working', 'idle', 'failed'));
drop index claims_live;
alter table claims drop column retired;
alter table claims add column queued boolean generated always as (state = 'queued') stored;
create index claims_live on claims (project, tree) where not queued;
analyze claims;
