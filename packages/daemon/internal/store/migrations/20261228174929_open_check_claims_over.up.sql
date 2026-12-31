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
-- The way back refuses a rollback past 20261228153458_task_workflow_imports while Dispatch has or may
-- have a project's task workflow work, which no earlier release can take back
-- (docs/rollbacks/20261228153458_task_workflow_imports.md). It refuses each rollback past this
-- migration, but no release lies between the two: they came in one change (#13801). Run only the
-- read-only do $way_back$ block first while the daemons still run, and again after every daemon
-- stops and before any row is deleted.
-- SQLSTATE LGW05 names the projects and refuses the rollback for the whole store.
-- Run the full way back in the grouped transaction that 20261228153509_issue_stopped_by requires.
-- A refusal in that transaction rolls back every block of the group.
-- On an allowed rollback, discard saved import requests that sent nothing and hold no receipts,
-- reports or continuations. The next upgrade can then capture a new plan the earlier release records.
--
-- begin;
-- do $way_back$
-- declare
--   held text;
-- begin
--   if to_regclass('task_workflow_imports') is not null and to_regclass('task_take_requests') is not null
--     and to_regclass('task_agent_launches') is not null then
--     select string_agg(distinct w.project, ', ' order by w.project) into held from (
--       select i.project from task_workflow_imports i
--         where i.payload ? 'plan' or i.payload ? 'person_wait'
--       union select i.project from task_workflow_imports i
--         join task_workflow_import_reports r on r.issue = i.issue
--       union select s.project from issues s where not issues_left_workflow(s.status)
--         and not exists (select from task_workflow_imports i where i.issue = s.key and i.imported_at is null)
--       union select split_part(r.issue, '-', 1) from task_take_requests r
--       union select split_part(l.issue, '-', 1) from task_agent_launches l) w;
--   end if;
--   if held is not null then
--     raise exception using errcode = 'LGW05', message = format('this store holds task workflow work of %s that Dispatch has or may have (task_workflow_imports, task_workflow_import_reports, task_take_requests, task_agent_launches), and no release before 20261228153458_task_workflow_imports can take it back. Keep this store, with every project in it, on this release: docs/rollbacks/20261228153458_task_workflow_imports.md', held);
--   end if;
-- end $way_back$;
-- do $discard_empty_imports$
-- begin
--   if to_regclass('task_workflow_imports') is not null then
--     delete from task_workflow_imports i
--       where i.receipt is null and i.payload is not null
--         and not exists (select from task_workflow_import_reports r where r.issue = i.issue)
--         and not exists (select from task_workflow_continuations c where c.issue = i.issue);
--   end if;
-- end $discard_empty_imports$;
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
