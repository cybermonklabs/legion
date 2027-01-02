-- The unique index events_write_id refuses a repeated write, so the table that did it before goes. Where the index is missing or
-- not valid, a repeat would be stored twice, and this file changes nothing and fails.
--
-- The table points to events, so its drop takes ACCESS EXCLUSIVE on events too, for a catalog-only change. At each try the
-- migration first waits half a second at most for events alone, and then does not wait for the table that goes. So a read or
-- write of an event queues behind it for half a second at most, and the runner tries again where another transaction holds
-- either.
--
-- No .down.sql: a release at or above the rollback floor runs without the table.
set local lock_timeout = '500ms';
lock table public.events in access exclusive mode;
lock table public.event_write_ids in access exclusive mode nowait;
-- legion-envoy-v@RELEASE@ stopped using event_write_ids.
-- squawk-ignore ban-drop-table
drop table public.event_write_ids;
drop function public.event_write_ids_row_security_stamp();
