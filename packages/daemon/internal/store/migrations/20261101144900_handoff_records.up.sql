-- 20261101144900_handoff_records.up.sql — the Dispatch handoff record a role's completion of its current
-- file-backed phase named (planning, implementing, testing, reviewing), and that record's version
-- among its phase's records, which the next worker's task names. Both are emptied with
-- handoff_commit when the role starts its next phase or round, and by a new generation. A row
-- written before this migration names no record; its last_handoff keeps the commit the role last
-- reported, which no record id equals.
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack), run with the daemon stopped: it drops both columns, with the row
-- schema_version records for this migration. The release before names every column it reads and
-- writes on phases, so it would boot with the columns left in place, but it never clears them: a
-- role it starts on a new phase or round keeps the record of its last one, and an upgrade back to
-- this release would read that record as the new phase's completion. Dropping the columns and the
-- row makes that upgrade apply this file again, to empty columns.
--
-- begin;
-- alter table phases drop column if exists handoff_record, drop column if exists handoff_version;
-- delete from schema_version where version = 20261101144900;
-- commit;
alter table phases
  add column handoff_record text not null default '',
  add column handoff_version integer not null default 0 check (handoff_version >= 0);
