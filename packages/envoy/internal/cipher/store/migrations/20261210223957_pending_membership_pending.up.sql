-- pgmigrate:non-transactional
create index concurrently if not exists pending_memberships_pending on pending_memberships
  (approver, created_at desc, record_id desc) include (pending) where pending is not null;
