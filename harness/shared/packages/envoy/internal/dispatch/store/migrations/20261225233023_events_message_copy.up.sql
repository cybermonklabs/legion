-- pgmigrate:non-transactional
-- Summary repair matches both stored message-id payload forms, including message types outside the as-of index.
-- This exact expression and predicate serve its row-local lookup; the existing payload->>'id' index does not.
-- The build is deferred and concurrent so reading the event log holds neither readiness nor ordinary writes.
create index concurrently if not exists events_message_copy
    on public.events ((coalesce(payload ->> 'message_id', payload ->> 'id')))
    where type like 'message.%';
