-- pgmigrate:non-transactional
-- 20261206180445_audit_at_id.up.sql: audit rows by (at, id), which a period's read walks in
-- order. It is not UNIQUE: a concurrent build runs only a non-unique CREATE INDEX CONCURRENTLY IF
-- NOT EXISTS (pgmigrate/nontransactional.go, concurrentIndex), and the id primary key the
-- unpartitioned table keeps already makes every (at, id) pair unique. A failed build leaves an
-- INVALID index of this name, which the runner drops and builds again on its next attempt.
create index concurrently if not exists audit_at_id on audit (at, id);
