-- A review assignment (review_assignments) and a review the daemon submits (submitted_reviews) may
-- name the head of a pull request in a SHA-256 repository, 64 lowercase hex digits as GitHub names
-- it, beside a SHA-1 repository's 40 (assign_review, submit_review, commitid.Valid). Each table's
-- head check, review_assignments_head_check and submitted_reviews_head_check, held it to 40 digits.
--
-- A widening: every row the old checks admit, the new ones admit, and the preceding daemon writes
-- only a head of 40 digits, which both admit. Each drop and add is one statement; the add is not
-- valid, so it scans no stored row and still refuses every row written after it, and ACCESS
-- EXCLUSIVE on each table lasts for the catalog write alone.
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack). It restores the checks the release before this one holds, validated checks
-- of a 40-digit head, as 20261213104702 and 20261217084901 created them, so a rollback past this
-- migration leaves both tables the schema that release knows. It scans the stored rows as it
-- validates; a store is clean of 64-digit review heads unless this release recorded one, which
-- the release before could neither write nor read back, so the way back first deletes each such
-- row: an assignment the release before cannot serve, whose reviewer the architect assigns again,
-- and a submission whose review GitHub holds, which the release before reads as nobody's. It also
-- deletes the row schema_version records for this migration, so the roll forward applies it
-- again. Run it with every project's daemon on that database stopped. Each statement runs again
-- with no error.
--
-- begin;
-- delete from review_assignments where head !~ '^[0-9a-f]{40}$';
-- delete from submitted_reviews where head !~ '^[0-9a-f]{40}$';
-- alter table review_assignments drop constraint if exists review_assignments_head_check,
--   add constraint review_assignments_head_check check (head ~ '^[0-9a-f]{40}$');
-- alter table submitted_reviews drop constraint if exists submitted_reviews_head_check,
--   add constraint submitted_reviews_head_check check (head ~ '^[0-9a-f]{40}$');
-- delete from schema_version where version = 20261224171038;
-- commit;
alter table review_assignments
  drop constraint review_assignments_head_check,
  add constraint review_assignments_head_check check (head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table submitted_reviews
  drop constraint submitted_reviews_head_check,
  add constraint submitted_reviews_head_check check (head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
