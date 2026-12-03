-- 20261203194600_status_count_owners.up.sql records the outbox row that owns a
-- counted status and the row on which a provisional gate mark depends.
-- It is the newest migration, above 20261203194500_retention_end and main's
-- 20261203085337_phase_step_key. Its recorded version remains the highest on rollback.
-- A rollback leaves these columns, the partial index and this version in place.
-- The no-tree way back clears the project's owners and provisional marks.
-- The old daemon does not name the columns, and its inserts take the defaults.
alter table issues
  add column status_owner bigint,
  add column status_unlink boolean not null default false,
  add column gate_mark_owner bigint;

create index issues_gate_mark_owner on issues (gate_mark_owner) where gate_mark_owner is not null;
