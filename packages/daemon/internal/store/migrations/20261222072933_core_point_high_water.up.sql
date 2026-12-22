-- An obligation table can be removed while its spent point keys remain. An index by project
-- and number lets the first new row recover its old high-water mark without reading other
-- projects or ordinary events.
--
-- Way back, with the daemons stopped:
--
-- begin;
-- drop index core_events_spent_point;
-- drop function legion_spent_point_id(text);
-- delete from schema_version where version = 20261222072933;
-- commit;

-- Use the producer's positive decimal form; an unrelated or oversized event key is not a
-- spent point. Guard the bigint cast even when PostgreSQL does not use the index.
create function legion_spent_point_id(event_key text) returns bigint
language sql immutable strict parallel safe
return case
  when event_key collate "C" ~ '^point:[^:]+:(0|[1-9][0-9]{0,18})$'
    and (length(split_part(event_key, ':', 3)) < 19
      or split_part(event_key, ':', 3) collate "C" <= '9223372036854775807')
    then split_part(event_key, ':', 3)::bigint
end;

create index core_events_spent_point on core_events
  (core, (split_part(key, ':', 2)), (legion_spent_point_id(key)))
  where legion_spent_point_id(key) is not null;
