-- The daemon fills null values at boot using the same workflow decision as live writes.
-- Roll back with all daemons stopped so an older reader cannot see a queued closeWaits event.
--
-- begin;
-- delete from outbox where kind = 'state_change' and payload->'changes' @> '[{"field":"closeWaits"}]'::jsonb;
-- alter table issues drop column observed_close_waits;
-- delete from schema_version where version = 20261222071414;
-- commit;
alter table issues add column observed_close_waits boolean;
