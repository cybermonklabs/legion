-- pgmigrate:non-transactional
-- The last keys are the range's bounds, so the scan compares them with now()
-- before any heap visit. Deduplication is off for the reason the stored-pending
-- index gives: merged versions of one row could not be marked dead.
create index concurrently if not exists pending_membership_entries_pending on pending_membership_entries
  (approver, created_at desc, record_id desc, pending_from, pending_until) with (deduplicate_items = off) where pending is not null;
