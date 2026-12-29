-- pgmigrate:non-transactional
--
-- An after read of a session's answers (sessionanswers.Changes) names an item removed only where
-- the session's list held it at the read that took the cursor, and it reads that from the event
-- log at or below the cursor's event: each delivery attempt of a touched post commits a receipt
-- (comment.delivery, message.delivery) beside every change, so the latest receipt of an attempt at
-- or below the cursor's event is its state then. The reach reads the receipts of the touched posts
-- through this index, keyed by the post each receipt's attempt delivers and bounded by the
-- cursor's event id: no receipt of another post and none after the cursor. With no index that keys
-- a receipt's post, the read takes every event at or below the cursor along events_pkey. The index
-- is partial on the post being named as well as on the two types, which the reach states: a read
-- of those types that names no post, such as the answers read's scan of a session's failed
-- receipts (events_session_failed_message_deliveries), implies no such predicate, so the planner
-- never takes this index in place of that read's own.
--
-- It is built `concurrently`, outside the runner's transaction, as
-- 20261223090103_events_person_words_published is: events is the largest table a Dispatch
-- deployment holds, a plain build holds SHARE on it, which blocks every write to it, for as long as
-- the build reads the table, and a concurrent build takes SHARE UPDATE EXCLUSIVE, which no read or
-- write of an event waits on. A failed concurrent build leaves an INVALID index of this name on
-- events, which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next
-- attempt. With DISPATCH_MIGRATE_STEP=on, `envoy-dispatch migrate` builds it before the rollout;
-- with it off, a starting server builds it before it serves, which adds to its startup time.
--
-- The release before this one reads no part of it, and Postgres keeps it on that release's writes
-- as on this one's. Nothing depends on it, so rolling back past it is an image rollback alone; the
-- .down.sql drops it.
create index concurrently if not exists events_delivery_receipts
    on events ((coalesce(payload->>'comment_id', payload->>'message_id')), id)
    where type in ('comment.delivery', 'message.delivery')
      and coalesce(payload->>'comment_id', payload->>'message_id') is not null;
