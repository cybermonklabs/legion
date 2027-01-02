-- Apply only after every serving process wakes its readers of the event log
-- from events.LogWaker, which reads the standing search queue rows every 500 ms.
-- A build from before the release whose event stream relay wakes so needs the
-- notification and must stop first; the down file makes it again.
-- The queue-filling triggers and functions remain in place.
-- The timeout bounds lock acquisition, not the granted lock through commit.
set local lock_timeout = '1s';

drop trigger if exists search_items_queue_notify on public.search_items_queue;
-- squawk-ignore ban-drop-function
drop function if exists public.search_items_queue_notify();
