-- pgmigrate:non-transactional
create index concurrently if not exists pending_membership_entries_expired_due on pending_membership_entries
  (approver, lower(expired)) include (created_at, record_id) where expired is not null and not lower_inf(expired);
