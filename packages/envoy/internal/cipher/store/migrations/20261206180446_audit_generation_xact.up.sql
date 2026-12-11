-- pgmigrate:non-transactional
-- 20261206180446_audit_generation_xact.up.sql: the export's keyset over a generation's rows that
-- hold a transaction id, in (xact_id, id) order. at rides in the index's leaf, so the oldest at of
-- the unexported tail is read from the index alone. Not UNIQUE, as every concurrent build here
-- is (pgmigrate/nontransactional.go, concurrentIndex); a failed build is dropped and built again
-- on the runner's next attempt.
create index concurrently if not exists audit_generation_xact on audit (source_generation, xact_id, id) include (at);
