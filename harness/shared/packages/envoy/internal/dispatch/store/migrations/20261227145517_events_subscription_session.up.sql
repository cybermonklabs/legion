-- pgmigrate:non-transactional
-- A session's program asks for the open unsubscribe requests of its own session on every issue and document, which no owner's index narrows.
create index concurrently if not exists events_subscription_session
    on events ((payload ->> 'session_id'))
    where type in ('subscription.remove_requested', 'subscription.removed');
