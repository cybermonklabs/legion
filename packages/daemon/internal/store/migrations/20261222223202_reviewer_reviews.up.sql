-- Before starting a release that ignores reviewer_reviews, discard this project's
-- per-reviewer votes. The earlier daemon can change the singular review fields,
-- but cannot keep the votes current. The column and version stay in place, so a
-- later upgrade reads the singular fields until new reviews populate the map.
--
-- update pull_requests set reviewer_reviews = null
-- where reviewer_reviews is not null and split_part(issue, '-', 1) = '<PROJECT>';
alter table pull_requests add column reviewer_reviews jsonb;
