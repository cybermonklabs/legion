-- A defect a role reports (kind 'defect') may name the head of a pull request in a SHA-256
-- repository, 64 lowercase hex digits as GitHub names it, beside a SHA-1 repository's 40
-- (report_defect, api's reportDefect, commitid.Valid). defects_check held that head to 40 digits.
--
-- A widening: every row the old check admits, the new one admits, and the preceding daemon writes
-- only a head of 40 digits, which both admit. The drop and the add are one statement; the add is
-- not valid, so it scans no stored row and still refuses every row written after it, and ACCESS
-- EXCLUSIVE on defects lasts for the catalog write alone.
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack). It narrows nothing: the widened check admits every row the preceding
-- daemon writes, and narrowing it again would break that daemon, which updates a defect's row when
-- it carries, merges, withdraws or closes it, so each such transaction over a defect stored at a
-- 64-digit head would fail on every try. It deletes the row schema_version records for this
-- migration, so the roll forward applies it again: 20261201223437's way back (block B) drops
-- defects, and its roll forward makes the table again with the 40-digit check, which this
-- migration then widens. Applied again over the widened check, it drops and adds the same check.
-- It runs twice with no error.
--
-- begin;
-- delete from schema_version where version = 20261217212751;
-- commit;
alter table defects
  drop constraint defects_check,
  add constraint defects_check check (kind <> 'defect' or head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
