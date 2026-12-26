-- Reorder the locks in the issue-status trigger without rewriting any rows.
-- The existing trigger definitions and claim/status changes stay in place.
-- Run the way back with the daemon stopped, in recorded migration order.
--
-- begin;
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
-- delete from schema_version where version = 20261226053722;
-- commit;

create or replace function issues_status_moves_claims_over() returns trigger language plpgsql as $$
declare
  moved integer;
begin
  -- The start-failure writer and composed settlement reserve the
  -- project's obligation row before they lock a claim.
  perform 1 from core_obligation_tables
    where core = 'workflow' and project = new.project for update;
  perform 1 from claims where issue = new.key order by token for update;
  with marked as (
    update claims set over = (state = 'queued' and issues_left_workflow(new.status)),
        message_mark_at = case when state = 'queued' and issues_left_workflow(new.status) then null else message_mark_at end
      where issue = new.key and over is distinct from (state = 'queued' and issues_left_workflow(new.status))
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
