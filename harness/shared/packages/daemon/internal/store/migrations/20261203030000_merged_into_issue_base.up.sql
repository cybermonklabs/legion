-- 20261203030000_merged_into_issue_base.up.sql — keep the decision that a merge
-- went into another issue's branch, even when a new run clears the base's row.
-- Backfill recorded merges from the branches and repository names the store still holds.
--
-- To return to an earlier release, stop every daemon using the database first.
-- The way back drops only the decision and the version row, not the merges or waits.
--
-- begin;
-- alter table pull_requests drop column if exists merged_into_issue_base;
-- delete from schema_version where version = 20261203030000;
-- commit;
alter table pull_requests
    add column merged_into_issue_base boolean not null default false;

update pull_requests merged
set merged_into_issue_base = true
from issues owner
where owner.key = merged.issue
    and merged.state = 'merged'
    and owner.default_branch <> ''
    and merged.base <> ''
    and merged.base <> owner.default_branch
    and exists (
        select 1 from pull_requests base
        join issues base_owner on base_owner.key = base.issue
        where lower(base.repo) = lower(merged.repo)
            and base.branch = merged.base
            and base.issue <> merged.issue
            and base_owner.project = owner.project
    );
