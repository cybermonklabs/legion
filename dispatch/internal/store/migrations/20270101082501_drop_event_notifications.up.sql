-- Apply only after every serving process wakes its readers of the event log
-- from events.LogWaker, which observes committed events without a notification
-- from their writing transaction. A build from before the release whose event
-- stream relay wakes so needs the notification and must stop first; the down
-- file makes it again.
-- This file touches events alone; search queue cleanup commits separately.
-- The timeout bounds lock acquisition, not the granted lock through commit.
set local lock_timeout = '1s';

drop trigger if exists events_notify on public.events;
-- squawk-ignore ban-drop-function
drop function if exists public.events_notify();
