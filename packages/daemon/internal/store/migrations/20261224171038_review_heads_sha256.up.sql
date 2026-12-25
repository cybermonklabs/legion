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
-- A rollback past it keeps both widened checks, every review row of either width and the row
-- schema_version records for it. The release before writes only a head of 40 digits, which the
-- checks admit, and reads a stored head as text (record/submitted_reviews.go), so it runs on them
-- as on its own. A 64-digit submission keeps its GitHub review id, so after the roll forward the
-- retry of that review finds its receipt and posts no second review. A 64-digit assignment stays
-- as well. The release before refuses its head when it reads the assignment, before role-init
-- (daemon/github_reads.go), and charges that refusal to the reviewer's claim, which can fail the
-- claim (supervise/machine.go). After the roll forward, retry each reviewer claim that failed so:
-- the controller's retry, or the operator's `legion claims retry`. A way back that put the 40-digit
-- checks back would have to delete those rows first, and one that kept the checks would leave a
-- schema other than the release before's.
--
-- It carries no way back.
alter table review_assignments
  drop constraint review_assignments_head_check,
  add constraint review_assignments_head_check check (head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table submitted_reviews
  drop constraint submitted_reviews_head_check,
  add constraint submitted_reviews_head_check check (head ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
