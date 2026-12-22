-- 20261222151715_sinks_held_reviews.up.sql — a review of an issue held for its plan's unrecorded needs waits for the version.
--
-- The workflow core steps no event of an issue held for its plan's unrecorded needs, a review
-- among them. A review that arrived while the issue was held, by GitHub's webhook or by the review
-- App's submission through the daemon, was applied to nothing and lost. Each such review is now
-- kept in sinks_held_reviews, once for its issue's generation, the workflow core's event key of the
-- review and the entry the daemon's record of its submission names, with the review's fact as JSON
-- (workflow's keepHeldReview). The version that ends the hold takes each review kept for the
-- issue's generation, in the order they were kept, and gives it to the workflow core as the review
-- it is (workflow's giveHeldReviews).
--
-- The release before reads no such table. The way back drops it, with the reviews it keeps: such a
-- review is then lost as it was before this migration; and it deletes this migration's version row.
-- It runs twice with no error.
--
-- begin;
-- drop table if exists sinks_held_reviews;
-- delete from schema_version where version = 20261222151715;
-- commit;
create table sinks_held_reviews (
  id bigserial primary key,
  issue text not null references issues (key) on delete cascade,
  generation bigint not null check (generation >= 0),
  review_key text not null check (review_key <> ''),
  entry bigint not null check (entry >= 0),
  review jsonb not null,
  kept_at timestamptz not null,
  unique (issue, generation, review_key, entry)
);
