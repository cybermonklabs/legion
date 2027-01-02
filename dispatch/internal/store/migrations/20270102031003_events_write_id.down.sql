-- The primary key of event_write_ids goes on refusing a repeated write_id, so run this file only
-- while every server that runs still writes that table. The migration's version stays recorded: the
-- index comes back with the background job of a release that declares it, not with a later migrate.
drop index concurrently if exists public.events_write_id;
