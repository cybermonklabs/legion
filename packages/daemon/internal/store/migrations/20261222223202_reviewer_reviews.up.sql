-- Before starting a release that cannot maintain per-reviewer votes or round
-- clocks, clear both for the project. Keep the singular review fields, columns
-- and version. The later daemon can rebuild the votes from new reviews.
--
-- update pull_requests set reviewer_reviews = null
-- where reviewer_reviews is not null and split_part(issue, '-', 1) = '<PROJECT>';
-- update plan_tasks set review_round_started_at = null
-- where review_round_started_at is not null and split_part(issue, '-', 1) = '<PROJECT>';
alter table pull_requests add column reviewer_reviews jsonb;
alter table plan_tasks add column review_round_started_at timestamptz;
