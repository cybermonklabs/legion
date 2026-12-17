-- A defect a role reports (kind 'defect') may name the head of a pull request in a SHA-256
-- repository, 64 lowercase hex digits as GitHub names it, beside a SHA-1 repository's 40
-- (report_defect, api's reportDefect, commitid.Valid). defects_check held that head to 40 digits.
--
-- A widening: every row the old check admits, the new one admits, and the preceding daemon writes
-- only a head of 40 digits, which both admit. The drop and the add are one statement; the add is
-- not valid, so it scans no stored row and still refuses every row written after it, and ACCESS
-- EXCLUSIVE on defects lasts for the catalog write alone.
--
-- Way back: the preceding daemon refuses a 64-digit head at its route and never reads one. With the
-- daemon stopped:
--
-- begin;
-- alter table defects drop constraint defects_check,
--   add constraint defects_check check (kind <> 'defect' or head ~ '^[0-9a-f]{40}$') not valid;
-- delete from schema_version where version = 20261217212751;
-- commit;
alter table defects
  drop constraint defects_check,
  add constraint defects_check check (kind <> 'defect' or head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
