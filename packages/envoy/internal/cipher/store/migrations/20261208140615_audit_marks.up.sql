-- 20261208140615_audit_marks.up.sql
--
-- Disposable period-closure proofs, separate from the append-only audit and frozen facts.
-- The marker captures marked_at before its fresh transaction, takes the generation helper's
-- FOR SHARE lock and stores that transaction's own allocated marker_xid. No column default
-- substitutes a different clock, snapshot horizon or cached generation for those values.
-- Serving rights come from the canonical rights-policy producer before serving uses this table.
create table audit_marks (
  marked_at timestamptz not null,
  marker_xid xid8 not null,
  source_generation uuid not null
);

-- Closure looks only in the active generation; pruning ages every generation together and
-- keeps the newest time. Both indexes are built on this transaction's new, empty table.
create index audit_marks_generation_at on audit_marks (source_generation, marked_at) include (marker_xid);
create index audit_marks_at on audit_marks (marked_at);
