-- 20261214070125_submitted_reviews.up.sql — the reviews the daemon submits for a role as the
-- review App (record's SubmittedReview).
--
-- submitted_reviews holds one row for each submission of `POST /legion/v1/reviews/submit`, keyed
-- by the submission's request (a hash of the claim, the pull request, the head, the entry, the
-- event, the body and the inline comments): the issue whose claim submitted it, the pull request
-- (repo, number) and the head the review was posted at, its event, the claim and the session that
-- claim registered, and the entry the claim served. The route writes the row before it asks
-- GitHub, so a retry of the same request finds it and posts no second review; review_id and
-- submitted_at are GitHub's, written in the transaction that judges the review. The workflow reads
-- a review the review App submitted as the reviewer's own only where this table names it under the
-- reviewer's claim, at the head and entry the row holds; no review body is read for it.
--
-- No row is converted from what came before: a review submitted before this migration with a
-- Legion footer in its body has no row, and so is nobody's.
--
-- There is no down file. The way back is the transaction that ends this header, its last
-- paragraph (migrations.WayBack). The release before reads the footer of a review's body and no
-- row of this table, so a review submitted through the route after this migration, which carries
-- no footer, decides nothing there. The way back drops the table and deletes this migration's
-- schema_version row, so the roll forward applies this file again. Run it with every project's
-- daemon on that database stopped. Each statement runs again with no error.
--
-- begin;
-- drop table if exists submitted_reviews;
-- delete from schema_version where version = 20261214070125;
-- commit;
create table submitted_reviews (
  request text primary key check (request ~ '^[0-9a-f]{64}$'),
  issue text not null references issues (key) on delete cascade,
  repo text not null check (btrim(repo) <> ''),
  number integer not null check (number > 0),
  head text not null check (head ~ '^[0-9a-f]{40}$'),
  event text not null check (event in ('approve', 'request_changes', 'comment')),
  claim text not null check (btrim(claim) <> ''),
  session text not null,
  entry bigint not null check (entry >= 0),
  review_id bigint check (review_id > 0),
  submitted_at timestamptz,
  recorded_at timestamptz not null);
create unique index submitted_reviews_review on submitted_reviews (lower(repo), review_id) where review_id is not null;
create index submitted_reviews_issue on submitted_reviews (issue);
