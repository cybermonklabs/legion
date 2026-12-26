-- A second order of events.github_deliveries' rows, by repository, kind and the time Envoy received
-- each (INFRA-9398's Problems view). The table is ordered by (repository, fact_key), so a read of one
-- kind of delivery over a window, such as every pull request closed since a day, reads every
-- granule of every repository; the projection by_kind_time holds the same rows ordered by
-- (repository, kind, received_at), and ClickHouse reads a query's rows from it where that reads
-- fewer granules (optimize_use_projections, on by default), through events.github_deliveries_public
-- too. It holds every column (SELECT *), so a query that reads payload uses it as well.
--
-- A ReplacingMergeTree refuses a projection unless the table says what a merge does with it
-- (deduplicate_merge_projection_mode, 'throw' by default); 'rebuild' builds a merged part's
-- projection again from the rows the merge keeps, so the projection holds the rows the table holds.
--
-- A part inserted after this migration has the projection; a part written before it has none, and
-- a query that reads such a part reads that part as it did before. ALTER TABLE
-- events.github_deliveries MATERIALIZE PROJECTION by_kind_time builds it for the older parts: a
-- mutation, which this migration does not run (REFERENCE.md gives it, with when to run it).
--
-- Every statement can run again over what it made: MODIFY SETTING sets the same value, and ADD
-- PROJECTION IF NOT EXISTS.
ALTER TABLE events.github_deliveries MODIFY SETTING deduplicate_merge_projection_mode = 'rebuild';

ALTER TABLE events.github_deliveries ADD PROJECTION IF NOT EXISTS by_kind_time (SELECT * ORDER BY (repository, kind, received_at));
