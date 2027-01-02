-- The view event_delivery also gives the logins of the people who stand behind an event. Its other columns
-- and their order stay, so the previous build reads the view as before. The change waits for the open
-- reads of the view, so a try gives up after three seconds and the runner tries again.
set local lock_timeout = '3s';

create or replace view public.event_delivery with (security_invoker = true) as
select e.id, e.issue_key, e.seq, e.type, e.actor, e.payload, e.notify, e.created_at, e.artifact_id, e.project_key,
       case when s.id is not null then s.published_at else e.published_at end as published_at,
       case when s.id is not null then s.attempt_count else e.attempt_count end as attempt_count,
       case when s.id is not null then s.next_attempt_at else e.next_attempt_at end as next_attempt_at,
       case when s.id is not null then s.published_destinations else e.published_destinations end as published_destinations,
       case when s.id is not null then s.publish_error else e.publish_error end as publish_error,
       case when s.id is not null then s.refused_destinations else e.refused_destinations end as refused_destinations,
       case when s.id is not null then s.owed_keys else e.owed_keys end as owed_keys,
       case when s.id is not null then s.owed_seq else e.owed_seq end as owed_seq,
       e.caused_by
from public.events e left join public.event_delivery_state s on s.id = e.id;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (caused_by) on public.event_delivery to dispatch_reader;
  end if;
end
$$;
