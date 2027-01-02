-- pgmigrate:non-transactional
-- A session's name is looked up in the enrollments before Dispatch gets a token for it, and no other index
-- begins with it.
create index concurrently if not exists enrollments_session on enrollments (session_id)
  where session_id is not null;
