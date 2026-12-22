-- The daemon fills null values at boot using the same workflow decision as live writes.
-- Stop all daemons before rollback. Remove queued state events with either new field.
--
-- begin;
-- delete from outbox where kind = 'state_change' and (payload->'changes' @> '[{"field":"closeWaits"}]'::jsonb
--   or payload->'changes' @> '[{"field":"closeWaitRequester"}]'::jsonb);
-- alter table issues drop column observed_close_waits, drop column observed_close_wait_requester;
-- delete from schema_version where version = 20261222071414;
-- commit;
alter table issues add column observed_close_waits boolean, add column observed_close_wait_requester text;
