-- A defect a role reports (kind 'defect') may name the head of a pull request in a SHA-256
-- repository, 64 lowercase hex digits as GitHub names it, beside a SHA-1 repository's 40
-- (report_defect, api's reportDefect, commitid.Valid). defects_check held that head to 40 digits.
--
-- A widening: every row the old check admits, the new one admits, and the preceding daemon writes
-- only a head of 40 digits, which both admit. The drop and the add are one statement; the add is
-- not valid, so it scans no stored row and still refuses every row written after it, and ACCESS
-- EXCLUSIVE on defects lasts for the catalog write alone.
--
-- It carries no way back: the widened check admits every row the preceding daemon writes, so a
-- rollback past this release leaves it in place. Narrowing it again would break that daemon: it
-- updates a defect's row when it carries, merges, withdraws or closes it, and Postgres holds every
-- updated row to the check, so each such transaction over a defect stored at a 64-digit head would
-- fail on every try.
alter table defects
  drop constraint defects_check,
  add constraint defects_check check (kind <> 'defect' or head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
