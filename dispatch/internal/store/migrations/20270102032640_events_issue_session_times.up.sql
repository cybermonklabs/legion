-- pgmigrate:non-transactional
-- 20270102032640_events_issue_session_times.up.sql
--
-- The index behind the timeline's outside writes (api/issues/timeline_outside_writes.go): for each pair of an issue and a
-- session that wrote on it, the times of that session's events on that issue. It holds every session's events, whatever
-- form the session's id has; the read leaves out Legion's daemon by its name before it reads a pair.
--
-- events is larger than the step's bound, so the background job builds it (store/background-index-builds.md). Until then
-- the read finds each pair's events through events_session_actor_created_at_idx and the issue's events. On a history of
-- 4.7 million events with 625,000 on one tree, that took 0.79 s, and 7 of 9 timeline reads ran out of their second: their
-- outside writes were null and signs_incomplete true. With the index the read took 27 ms. The build took 8 s there and
-- waits for no ordinary read or write.
create index concurrently if not exists events_issue_session_times
    on public.events (issue_key, (actor->>'id'), created_at)
    where actor->>'kind' = 'session';
