-- 20261222071333_dismissed_reviews.up.sql — keeps dismissals apart from the submission order.
--
-- Only the submission carries the facts that tell whether the review would decide the round.
--
-- It carries no way back: older daemons omit the column from their inserts, which take its
-- default, and from their updates, which leave it as it stands.
alter table pull_requests add column dismissed_review_ids bigint[] not null default '{}';
