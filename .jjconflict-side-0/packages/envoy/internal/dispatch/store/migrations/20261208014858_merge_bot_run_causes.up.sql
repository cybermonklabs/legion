-- Each failed merge-group run attempt keeps its cause independently of head outcomes.
-- A new table: no existing rows are read, locked or rewritten; older builds do not use it.
create table merge_bot_run_causes (
    repo text not null,
    run bigint not null,
    -- GitHub's run_attempt is an API integer counter, distinct from the int64 run ID.
    -- https://docs.github.com/en/rest/actions/workflow-runs#get-a-workflow-run-attempt
    -- squawk-ignore prefer-bigint-over-int
    attempt integer not null,
    group_sha text not null,
    at timestamptz not null,
    verdict text not null check (verdict in ('lands', 'leaves', 'splits', 'runs_again', 'unknown')),
    -- named contains GitHub PullRequest.number values, signed 32-bit GraphQL Ints.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    named integer[] not null,
    tests text[] not null,
    cancelled boolean not null,
    primary key (repo, run, attempt),
    check (verdict in ('leaves', 'splits') or cardinality(named) = 0)
);

create index merge_bot_run_causes_at on merge_bot_run_causes (repo, at);
