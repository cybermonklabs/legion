-- 20261203062000_status_count_owners.up.sql records the outbox row that owns a
-- counted status and the row on which a provisional gate mark depends.
-- A rollback leaves these columns and this version in place. The no-tree way
-- back clears the project's owners and provisional marks; the old daemon does
-- not name the columns, and its inserts take these defaults.
alter table issues
  add column status_owner bigint,
  add column status_unlink boolean not null default false,
  add column gate_mark_owner bigint;
