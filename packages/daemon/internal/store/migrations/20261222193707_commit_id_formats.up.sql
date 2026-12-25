-- 20261222193707_commit_id_formats.up.sql — review_assignments_head_check and
-- submitted_reviews_head_check take a full commit id of each object format Legion works.
--
-- A review assignment names the head of the pull request its architect assigned
-- (review_assignments_head_check), and a review the daemon submits the head it reviewed
-- (submitted_reviews_head_check). 20261213104702_review_assignments and
-- 20261217084901_submitted_reviews held each to 40 lower-case hex digits, a commit id of a SHA-1
-- repository; 20261221053340_defect_head_sha256 widened the third, defects_check, already. Each
-- check here takes a full commit id of either format, 40 lower-case hex digits or the 64 of a
-- SHA-256 repository: its pattern is commitid.Pattern written out, and the store's
-- TestMigration20261222193707HoldsEachHeadCheckToCommitIDPattern holds each check to it. Each
-- check keeps its name, and every row the upgrade finds holds a 40-digit head, which the wider
-- check takes. Each is dropped where it stands before it is added, so the roll forward after this
-- file's way back applies it again.
--
-- The way back, the paragraph below, run with the daemon stopped, deletes this migration's
-- version row alone, so the roll forward applies this file again. The release before reads and
-- writes 40-digit heads, which the wider checks take, so they stay: a way back that wrote the
-- narrow checks again would fail on any row of a 64-digit head, and would write a 40-digit form
-- into a new file. It can run twice.
--
-- delete from schema_version where version = 20261222193707;
alter table review_assignments drop constraint if exists review_assignments_head_check,
  add constraint review_assignments_head_check check (head ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$');
alter table submitted_reviews drop constraint if exists submitted_reviews_head_check,
  add constraint submitted_reviews_head_check check (head ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$');
