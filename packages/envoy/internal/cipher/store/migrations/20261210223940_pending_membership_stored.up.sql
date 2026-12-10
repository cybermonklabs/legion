-- pgmigrate:non-transactional
create index concurrently if not exists pending_memberships_stored_pending on pending_memberships
  (approver, created_at desc, record_id desc) include (stored_pending) where stored_pending is not null;
