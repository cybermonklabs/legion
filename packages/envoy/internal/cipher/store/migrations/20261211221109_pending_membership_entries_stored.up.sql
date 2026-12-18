-- pgmigrate:non-transactional
-- The last key is the range's lower bound, so the scan compares it with now()
-- before any heap visit. Deduplication is off: an update that keeps a row's keys
-- would merge its versions into one posting list, which a scan cannot mark dead
-- while one version lives, so each later scan would fetch every dead version
-- from the heap until a vacuum.
create index concurrently if not exists pending_membership_entries_stored_pending on pending_membership_entries
  (approver, created_at desc, record_id desc, stored_pending_from) with (deduplicate_items = off) where stored_pending is not null;
