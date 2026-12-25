-- 20261224080638_claims_over.up.sql — no claim is stored retired or launch_uncertain, and a
-- claim the desired state can no longer want is marked over.
--
-- The claim words of INFRA-3570 (amendment v10 R42: the daemon knows of each session only that it
-- is starting, running or failed to start) took the retired and launch_uncertain states out of the
-- daemon. A claim whose session ended is queued with its session kept, and still holds its role; a
-- launch whose outcome a restart did not see is launching, which the boot releases as an
-- unfinished launch. This migration brings the stored rows to those words: each retired claim is
-- queued with no locator (a retired claim recorded no process), each launch_uncertain claim is
-- launching, and claims_state_check names neither state again.
--
-- A live read named the claims that are not retired, through the generated column retired and the
-- partial indexes claims_live (20261205105245_claims_reads) and claims_architect (built while the
-- daemon serves, store.Store.BuildClaimIndexes). A claim is over once it is queued and its issue has
-- left the workflow for good: its status is done, triage or icebox (issues_left_workflow). That is
-- what the desired state can no longer want of it. This migration turns retired into that mark: it
-- drops the column's generation expression, which keeps each row's value and rewrites nothing, and
-- renames it over. Each index that reads it reads over from then on, under its own name and file
-- (an index names a column by its number, not its name), so no index is built, dropped or rebuilt
-- here, and no claim write waits on this migration for longer than its updates take
-- (TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone). The mark is then written by two
-- triggers in the transaction of the write that changes it, so no writer can forget it:
--
-- - claims_over_follows_state, before each insert of a claim and each update of its state or issue,
--   computes it from the claim's state and its issue's stored status (claims_over). A turn's write
--   leaves it as it was, and so does the end or the start of a session of an issue in the workflow,
--   so those writes stay HOT where their page has room: only a claim's move into or out of over
--   changes an indexed column.
-- - issues_status_moves_claims_over, after each insert of an issue and each update that changes its
--   status, marks over each queued claim of an issue that left the workflow for good, and clears it
--   where the issue came back. It first locks every claim of the issue (for update), so a claim
--   write in flight, whose own trigger read the issue's status before this write committed, is
--   committed before the trigger computes the mark from it. A re-admission reuses the claim's row (a
--   token is of the project, the issue and the role, not of a generation), so the status write that
--   brings the issue back to the workflow makes its claims live again in that same transaction,
--   before the admission of the new generation reads them. Where it moves the mark of a claim of
--   the issue's own project (the key's project, claim.KeyOfProject, which store.EnqueueRoleHolders
--   also checks), it queues the issue's one role-holders publication (store.EnqueueRoleHolders'
--   row, made due now), since an over claim holds no role Dispatch is told of
--   (record.Postgres.RoleHolders); a row keyed by an issue of another project is run only by that
--   project's daemon, against its own claims. A claim write that moves the mark queues it in Go
--   (store.putClaimRow). Only a daemon with a workflow writes issue rows, and only that daemon
--   runs an outbox and turns the publication on (store.PublishRoleHolders), so a daemon with no
--   workflow never fires this trigger.
--
-- A claim that becomes over loses its message mark (message_mark_at): nothing it was marked for
-- waits on it any more, and a later wake that starts it again, a retro's, marks it again.
--
-- A claim of no issue (the project's controller) is never over, and neither is a claim of an issue
-- the store records no row of. Nor is a claim whose role holds an open production check of its
-- issue: that check is work the issue's close waits for (R22), the checking agent keeps its work
-- (R42), and an over claim holds no live row for its role to read, so a boot would replay nothing
-- for the checker and the check would never be looked at again. The backfill runs in this
-- migration's transaction under the daemon's migration lock and ends by analyzing claims, so that
-- the planner has the mark's statistics from the first sweep.
--
-- Run the way back with every daemon sharing the database stopped, in its place among the ways back
-- the store's recorded application order determines ("The ways back a rollback runs" in
-- docs/kubernetes.md). It makes retired again each claim this migration queued from retired that is
-- still queued (claims_queued_from_retired records their tokens), and each over claim, the claims
-- the release before reads as over, and puts back the generated column retired. A column cannot
-- take a generation expression back, so the way back drops over and adds retired again, which
-- rewrites claims and drops the indexes that read over; it makes claims_live again as
-- 20261205105245_claims_reads and 20261212194018_claims_without_deduplication made it and
-- claims_issue_lifecycle as 20261211045931_issues_lingering_roots made it, and the release before
-- builds claims_architect again while it serves. A launch this migration made
-- launching stays launching, which the release before boots as a launch under way.
-- claims_queued_from_retired has no other reader; the release after the last one that can roll back
-- to before this migration drops it.
--
-- begin;
-- drop trigger if exists issues_status_changes_move_claims_over on issues;
-- drop trigger if exists issues_status_moves_claims_over on issues;
-- drop trigger if exists claims_over_follows_state on claims;
-- drop function if exists issues_status_moves_claims_over();
-- drop function if exists claims_over_follows_state();
-- alter table claims drop constraint if exists claims_state_check;
-- alter table claims add constraint claims_state_check check (state in (
--   'queued', 'launch_uncertain', 'launching', 'shim_connected', 'registered', 'ready',
--   'working', 'idle', 'failed', 'retired'));
-- update claims set state = 'retired', locator = null where over
--   or (state = 'queued' and token in (select token from claims_queued_from_retired));
-- drop table if exists claims_queued_from_retired;
-- alter table claims drop column if exists over;
-- drop function if exists claims_over(text, text, text);
-- drop function if exists claims_over_in(text, text, text, text);
-- drop function if exists issues_left_workflow(text);
-- alter table claims add column retired boolean generated always as (state = 'retired') stored;
-- create index claims_live on claims (project, tree) with (deduplicate_items = off) where not retired;
-- create index if not exists claims_issue_lifecycle on claims (retired, issue collate "C", project)
--     where strpos(issue, '-') > 0;
-- analyze claims;
-- delete from schema_version where version = 20261224080638;
-- commit;
create table claims_queued_from_retired (token text primary key);
insert into claims_queued_from_retired (token) select token from claims where state = 'retired';
update claims set state = 'queued', locator = null where state = 'retired';
update claims set state = 'launching' where state = 'launch_uncertain';
alter table claims drop constraint if exists claims_state_check;
alter table claims add constraint claims_state_check check (state in (
  'queued', 'launching', 'shim_connected', 'registered', 'ready', 'working', 'idle', 'failed'));
alter table claims alter column retired drop expression;
alter table claims rename column retired to over;
alter table claims alter column over set default false;

create function issues_left_workflow(issue_status text) returns boolean language sql immutable as $$
  select issue_status in ('done', 'triage', 'icebox')
$$;

create function claims_over_in(claim_state text, issue_status text, claim_issue text, claim_role text)
  returns boolean language sql stable as $$
  select claim_state = 'queued' and issues_left_workflow(issue_status)
    and not exists (select 1 from production_checks c
      where c.issue = claim_issue and c.role = claim_role and c.closed_at is null)
$$;

create function claims_over(claim_state text, claim_issue text, claim_role text) returns boolean language sql stable as $$
  select exists (select 1 from issues i
    where i.key = claim_issue and claims_over_in(claim_state, i.status, claim_issue, claim_role))
$$;

create function claims_over_follows_state() returns trigger language plpgsql as $$
begin
  new.over := claims_over(new.state, new.issue, new.role);
  if new.over then
    if tg_op = 'INSERT' then
      new.message_mark_at := null;
    elsif not old.over then
      new.message_mark_at := null;
    end if;
  end if;
  return new;
end
$$;

create trigger claims_over_follows_state before insert or update of state, issue on claims
  for each row execute function claims_over_follows_state();

create function issues_status_moves_claims_over() returns trigger language plpgsql as $$
declare
  moved integer;
begin
  perform 1 from claims where issue = new.key for update;
  with marked as (
    update claims set over = claims_over_in(state, new.status, issue, role),
        message_mark_at = case when claims_over_in(state, new.status, issue, role) then null else message_mark_at end
      where issue = new.key and over is distinct from claims_over_in(state, new.status, issue, role)
      returning project)
  select count(*) into moved from marked where lower(project) = lower(split_part(new.key, '-', 1));
  if moved > 0 then
    insert into outbox (kind, issue, payload, attempts, next_at, last_error)
      values ('role_holders_publish', new.key, jsonb_build_object('issue', new.key), 0, now(), '')
      on conflict (issue) where kind = 'role_holders_publish'
      do update set next_at = least(outbox.next_at, excluded.next_at),
        lease_token = case when outbox.lease_token = '' or outbox.lease_token like '%+queued-again'
          then outbox.lease_token else outbox.lease_token || '+queued-again' end;
  end if;
  return null;
end
$$;

create trigger issues_status_moves_claims_over after insert on issues
  for each row execute function issues_status_moves_claims_over();
create trigger issues_status_changes_move_claims_over after update of status on issues
  for each row when (old.status is distinct from new.status) execute function issues_status_moves_claims_over();

update claims set over = claims_over(state, issue, role) where over is distinct from claims_over(state, issue, role);
alter table claims alter column over set not null;
analyze claims;
