-- pgmigrate:non-transactional
create index concurrently if not exists pending_membership_entries_expired_stored on pending_membership_entries
  (approver, created_at desc, record_id desc) where expired is not null and lower_inf(expired);
