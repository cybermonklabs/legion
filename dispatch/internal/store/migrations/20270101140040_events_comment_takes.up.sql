-- pgmigrate:non-transactional
-- 20270101140040_events_comment_takes.up.sql
--
-- The index behind the look-up of a comment's receipts beyond its deliveries: the events that say that an agent took a post
-- up (comment.accepted) or that a stop took it back (comment.withdrawn), by the comment. events_comment_receipts keeps the
-- deliveries, so no event stands in both, and the save of any other event pays for the condition alone.
-- dispatch_comment_receipt_event_keys (20270101140050) reads both indexes.
--
-- Until the background job has built it (store/background-index-builds.md) that function reads events without it, and no
-- release calls the function yet. A concurrent build waits for no ordinary read or write.
create index concurrently if not exists events_comment_takes
    on public.events ((payload->>'comment_id'), id desc) where type in ('comment.accepted', 'comment.withdrawn');
