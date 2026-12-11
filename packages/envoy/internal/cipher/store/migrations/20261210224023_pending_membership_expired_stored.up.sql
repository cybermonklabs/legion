-- pgmigrate:non-transactional
create index concurrently if not exists pending_memberships_expired_stored on pending_memberships
  (approver, created_at desc, record_id desc) where expired is not null and lower_inf(expired);
