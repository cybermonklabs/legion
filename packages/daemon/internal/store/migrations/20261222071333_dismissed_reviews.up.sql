-- 20261222071333_dismissed_reviews.up.sql — keeps the ids of GitHub review dismissals on the
-- pull request, apart from the submission order.
--
-- Only the submission carries the facts that tell whether the review would decide the round.
--
-- It carries no way back: the release before names no dismissed_review_ids, so its insert
-- takes the column's default and its upsert leaves the column as it stands.
alter table pull_requests add column dismissed_review_ids bigint[] not null default '{}';
