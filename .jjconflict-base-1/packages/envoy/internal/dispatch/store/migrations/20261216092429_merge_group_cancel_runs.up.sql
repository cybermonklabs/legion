-- 20261216092429_merge_group_cancel_runs.up.sql
--
-- The merge-group cancel's record of the runs of its workflows on merge queue branches, each as
-- the newest workflow_run webhook of the run named it. The delivery intake writes a run's row from
-- each such envelope of a repository and workflow DISPATCH_MERGE_GROUP_CANCELS names, and the
-- cancel worker reads the rows to choose which runs it reads from GitHub by their IDs: every fact
-- its decision reads comes from those reads, never from a row. Package
-- internal/dispatch/mergewindow/cancel holds every statement on the table.
--
--   repo, workflow     the list's entry: the repository, lowercased, and its workflow file.
--   run_id             the run.
--   run_attempt        the attempt the newest envelope named.
--   event              the run's trigger event, as GitHub names it.
--   head_branch        the run's gh-readonly-queue branch, with no refs/heads/.
--   head_sha           the run's head commit.
--   status             the run's status as the newest envelope named it.
--   updated_at         GitHub's updated_at of the run as the newest envelope named it.
--   received_at        when Dispatch wrote the row last.
--
-- One new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations").
create table merge_group_cancel_runs (
    repo text not null,
    workflow text not null,
    run_id bigint not null,
    -- GitHub's run_attempt is an API integer counter, distinct from the int64 run ID.
    -- https://docs.github.com/en/rest/actions/workflow-runs#get-a-workflow-run-attempt
    -- squawk-ignore prefer-bigint-over-int
    run_attempt integer not null,
    event text not null,
    head_branch text not null,
    head_sha text not null,
    status text not null,
    updated_at timestamptz not null,
    received_at timestamptz not null,
    primary key (repo, workflow, run_id)
);

-- The runs of one branch and head: the worker's read of a destroyed group's runs and of an asking
-- run.
create index merge_group_cancel_runs_head on merge_group_cancel_runs (repo, workflow, head_branch, head_sha);
