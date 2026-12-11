-- pgmigrate:non-transactional
-- 20261206180447_audit_generation_legacy.up.sql: the export's keyset over a generation's legacy
-- rows, written before the expansion gave xact_id its default, in id order, with at in the leaf
-- as in audit_generation_xact. Partial, so it holds those rows alone and no row written since.
-- Not UNIQUE (pgmigrate/nontransactional.go, concurrentIndex); a failed build is dropped and
-- built again on the runner's next attempt.
create index concurrently if not exists audit_generation_legacy on audit (source_generation, id) include (at) where xact_id is null;
