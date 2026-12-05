-- 20261204000500_stacked_merge_snapshots.up.sql — clear each merge snapshot a release before this
-- one wrote from a merge into another issue's branch.
--
-- Releases before this one saved a merged pull request row as the issue's merge snapshot
-- (issues.merge_number, merge_head, merge_sha, merge_base, merge_repo, merged_at) whether or not
-- that merge went into another issue's branch. A merge into another issue's branch is not the
-- issue's merge, and keeping such a snapshot makes merge history take it as the known merge and
-- makes a next change start its branch from the other issue's branch. This migration sets all six
-- snapshot columns to null (issues_merge_snapshot_check requires all or none) on each issue whose
-- snapshot's merge_base is the branch of another issue's pull request in the same project and
-- repository (compared without case on repo), where default_branch and merge_base are non-empty
-- and merge_base differs from default_branch — the same test 20261203030000_merged_into_issue_base
-- uses. A snapshot whose base is the default branch, a base of the project's own (no pull request
-- of another issue has it as its branch), the issue's own branch, a branch of another repository,
-- or a branch of another project stays.
--
-- Limit: where a clear already deleted the base issue's pull_requests row, the store no longer
-- holds that branch, so the snapshot stays.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped, before the way back of 20261204000400_tree_run and every migration below it,
-- since the ways back of a rollback run newest first. A rollback to a release that holds
-- 20261201223437_done_by_checks (such as legion-v26.92.0) runs after this one the way back of
-- 20261204000400_tree_run, then, on a database that recorded them, the ways back of
-- 20261204000300_delivery_branch, 20261204000201_waited_starts, 20261204000200_step_wait,
-- 20261204000100_task_held and 20261203110224_claim_session_agent, in that order, none of which
-- legion-v26.92.0 holds, and then only block A of 20261201223437_done_by_checks for each project,
-- and no block B and no other way back. It deletes only this migration's schema_version row, so
-- the roll forward applies this file again: a cleared snapshot is not restored, and that loses
-- nothing, because the release before reads a stacked merge as the issue's merge, and that read is
-- the fault this change removes. Each statement runs again with no error.
--
-- begin;
-- delete from schema_version where version = 20261204000500;
-- commit;
update issues owner
set merge_number = null,
    merge_head = null,
    merge_sha = null,
    merge_base = null,
    merge_repo = null,
    merged_at = null
where owner.merge_number is not null
    and owner.default_branch <> ''
    and owner.merge_base <> ''
    and owner.merge_base <> owner.default_branch
    and exists (
        select 1 from pull_requests base
        join issues base_owner on base_owner.key = base.issue
        where lower(base.repo) = lower(owner.merge_repo)
            and base.branch = owner.merge_base
            and base.issue <> owner.key
            and base_owner.project = owner.project
    );
