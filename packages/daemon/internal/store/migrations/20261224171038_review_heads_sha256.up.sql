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
-- (migrations.WayBack). It keeps both widened checks: the release before writes only a head of
-- 40 digits, which they admit, and reads a stored head as text (record/submitted_reviews.go), so
-- it runs on them as on its own. It keeps every submitted review: a 64-digit submission keeps its
-- GitHub review id, so after the roll forward the retry of that review finds its receipt and
-- posts no second review. It deletes each 64-digit assignment, whose reviewer the release before
-- would launch at a head its role-init refuses until the launch failures run out; after the roll
-- forward the architect assigns that reviewer again. It also deletes the row schema_version
-- records for this migration, so the roll forward applies it again, which drops and adds the same
-- checks. Each statement runs again with no error.
--
-- begin;
-- delete from review_assignments where head !~ '^[0-9a-f]{40}$';
-- delete from schema_version where version = 20261224171038;
-- commit;
alter table review_assignments
  drop constraint review_assignments_head_check,
  add constraint review_assignments_head_check check (head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table submitted_reviews
  drop constraint submitted_reviews_head_check,
  add constraint submitted_reviews_head_check check (head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
