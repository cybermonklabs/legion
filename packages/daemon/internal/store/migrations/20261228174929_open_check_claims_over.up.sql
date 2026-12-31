-- 20261228174929_open_check_claims_over.up.sql — a queued checker keeps its claim while its check is open.
--
-- A queued claim of an issue that has left the workflow stays live while its role holds an open
-- production check. The row trigger, the issue-status trigger and the backfill share that rule.
-- The backfill makes previously marked-over checkers live again so the daemon can recover them on boot.
--
-- Run the way back with every daemon sharing the database stopped, in reverse recorded application
-- order (docs/kubernetes/the-ways-back-a-rollback-runs.md). It restores the two-argument function,
-- both trigger functions and the prior marks, clears message marks on claims it marks over, and
-- deletes this version from schema_version so a roll forward applies it again.
--
-- #13801 brought this migration with 20261228153458_task_workflow_imports, and it is the newest of
-- that change with a way back, so of the ways back of a rollback past the task import, it runs the
-- first of that change's. docs/rollbacks/20261228153458_task_workflow_imports.md forbids that
-- rollback once Dispatch holds a project's work: no earlier release can take it back. So, before it
-- changes anything, the way back refuses with SQLSTATE LGW05 while task_workflow_imports holds an
-- import that Dispatch took (imported_at is set), and names the projects. The refusal holds the
-- whole store, also its projects with no imported work. A store with no such import rolls back as
-- before. The ways back of the migrations of later changes run before this one,
-- and the refusal cannot come before them: start this release again, and its Migrate applies again
-- each migration whose way back deleted its version row (docs/kubernetes/the-ways-back-a-rollback-runs.md).
--
-- begin;
-- do $way_back$
-- declare
--   imported text;
-- begin
--   if to_regclass('task_workflow_imports') is not null then
--     select string_agg(distinct project, ', ' order by project) into imported from task_workflow_imports where imported_at is not null;
--   end if;
--   if imported is not null then
--     raise exception using errcode = 'LGW05', message = format('task_workflow_imports holds work that Dispatch took for %s, and no release before 20261228153458_task_workflow_imports can take it back. Keep this store, with every project in it, on this release: docs/rollbacks/20261228153458_task_workflow_imports.md', imported);
--   end if;
-- end $way_back$;
-- create or replace function claims_over(claim_state text, claim_issue text) returns boolean language sql stable as $$
--   select claim_state = 'queued' and exists (select 1 from issues i
--     where i.key = claim_issue and issues_left_workflow(i.status))
-- $$;
-- create or replace function claims_over_follows_state() returns trigger language plpgsql as $$
-- begin
--   new.over := claims_over(new.state, new.issue);
--   if new.over then
--     if tg_op = 'INSERT' then
--       new.message_mark_at := null;
--     elsif not old.over then
--       new.message_mark_at := null;
--     end if;
--   end if;
--   return new;
-- end
-- $$;
-- create or replace function issues_status_moves_claims_over() returns trigger language plpgsql as $$
-- declare
--   moved integer;
-- begin
--   perform 1 from claims where issue = new.key for update;
--   with marked as (
--     update claims set over = (state = 'queued' and issues_left_workflow(new.status)),
--         message_mark_at = case when state = 'queued' and issues_left_workflow(new.status) then null else message_mark_at end
--       where issue = new.key and over is distinct from (state = 'queued' and issues_left_workflow(new.status))
--       returning project)
--   select count(*) into moved from marked where lower(project) = lower(split_part(new.key, '-', 1));
--   if moved > 0 then
--     insert into outbox (kind, issue, payload, attempts, next_at, last_error)
--       values ('role_holders_publish', new.key, jsonb_build_object('issue', new.key), 0, now(), '')
--       on conflict (issue) where kind = 'role_holders_publish'
--       do update set next_at = least(outbox.next_at, excluded.next_at),
--         lease_token = case when outbox.lease_token = '' or outbox.lease_token like '%+queued-again'
--           then outbox.lease_token else outbox.lease_token || '+queued-again' end;
--   end if;
--   return null;
-- end
-- $$;
-- drop function if exists claims_over(text, text, text);
-- drop function if exists claims_over_in(text, text, text, text);
-- update claims set over = claims_over(state, issue),
--     message_mark_at = case when claims_over(state, issue) then null else message_mark_at end
--   where over is distinct from claims_over(state, issue);
-- analyze claims;
-- delete from schema_version where version = 20261228174929;
-- commit;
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

create or replace function claims_over_follows_state() returns trigger language plpgsql as $$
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

create or replace function issues_status_moves_claims_over() returns trigger language plpgsql as $$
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

drop function claims_over(text, text);
update claims set over = claims_over(state, issue, role) where over is distinct from claims_over(state, issue, role);
analyze claims;
