-- 20261222161500_dismissed_reviews.up.sql — keeps the ids of GitHub review dismissals and the
-- latest applied decision order on the pull request, with the head that review was of, apart from
-- its own submission order, and the newest review submitted on the pull request itself.
--
-- Only the submission carries the facts that tell whether the review would decide the round.
--
-- It carries no way back: the release before names none of these columns, so its inserts take
-- their defaults and its upsert leaves them as they stand.
alter table pull_requests add column dismissed_review_ids bigint[] not null default '{}',
  add column review_applied bigint not null default 0,
  add column review_applied_at timestamptz not null default '0001-01-01 00:00:00+00',
  add column review_applied_head text not null default '',
  add column direct_review jsonb,
  add column review_fences jsonb;
