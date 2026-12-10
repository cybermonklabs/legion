-- pgmigrate:non-transactional
-- Each backfill batch selects the next uncomputed anchors in record-id order;
-- this avoids scanning the already computed history again for every batch.
create index concurrently if not exists pending_memberships_uncomputed on pending_memberships (record_id) where not computed;
