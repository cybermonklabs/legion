-- pgmigrate:non-transactional
create index concurrently if not exists pending_memberships_expired_due on pending_memberships
  (approver, lower(expired)) include (created_at, record_id) where expired is not null and not lower_inf(expired);
