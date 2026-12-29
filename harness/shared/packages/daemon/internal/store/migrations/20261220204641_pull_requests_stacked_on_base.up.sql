-- pull_requests_stacked_on_base indexes the merged pull requests recorded as merges into another
-- issue's branch (merged_into_issue_base) by the lowered repository and their base: the rows the
-- workflow reads at each merge into a branch that is not another issue's, to close the other
-- tasks' pull requests of each stacked merge that merge carries on (record's StackedMergesOnBase,
-- `lower(repo) = lower($1) and base = $2 and state = 'merged' and merged_into_issue_base`, the
-- state written as a literal so a prepared statement's generic plan can use the index). Without
-- it each such merge scans pull_requests, a table that only grows. It is partial on those rows, as
-- pull_requests_open_on_base is on the open rows. A release before this one reads the table the
-- same with the index in place.
-- Run the way back with every daemon sharing the database stopped, in its place among the ways
-- back the store's recorded application order determines. It drops the index and removes this
-- version, so a roll forward adds it again.
--
-- begin;
-- drop index if exists pull_requests_stacked_on_base;
-- delete from schema_version where version = 20261220204641;
-- commit;
create index pull_requests_stacked_on_base on pull_requests (lower(repo), base)
  where state = 'merged' and merged_into_issue_base;
