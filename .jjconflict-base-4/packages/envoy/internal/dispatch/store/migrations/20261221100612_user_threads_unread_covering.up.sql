-- pgmigrate:non-transactional
-- The unread reply count filters by project and, optionally, by issue or document. Include
-- those columns so a generic plan can count from the unread index without fetching table rows.
-- Build concurrently so replies and mark writes can continue. Keep the narrower index during
-- the rolling release; older builds and the candidate scan for bulk marks can still use it.
create index concurrently if not exists user_threads_unread_covering
    on user_threads (login, replied_at desc, thread_id desc)
    include (project_key, issue_key, artifact_id) where unread;
