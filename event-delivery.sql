\timing on
set maintenance_work_mem = '2GB';
insert into public.event_delivery_state (id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
select e.id, coalesce(e.published_at, e.created_at), e.attempt_count, null, e.published_destinations, e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq
  from public.events e on conflict (id) do nothing;
update public.event_delivery_rollout set cursor_id = through_id, seeded = true where one;
analyze public.event_delivery_state;
select 'EVENTS ' || (select count(*) from public.events) || ', with a row of their delivery ' || (select count(*) from public.event_delivery_state) || ', seeded ' || (select seeded from public.event_delivery_rollout where one);
