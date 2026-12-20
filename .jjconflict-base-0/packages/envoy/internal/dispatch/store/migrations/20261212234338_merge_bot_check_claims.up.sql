-- Add check-post claimant identities, all observed check ids, and an indexed
-- reconciliation cursor for duplicate or interrupted check and CI writes.
-- Rollout: expand only bot tree-check state. Defaults keep older writers valid,
-- and older readers ignore the added columns. Apply before land activation;
-- production remains off/print until cutover approval.
alter table merge_bot_tree_checks
    add column claimant uuid,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    add column number int not null default 0,
    add column check_runs jsonb not null default '[]',
    add column reconcile_active boolean not null default true,
    add column reconciled_at timestamptz;

-- This release creates the tree-check table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_tree_checks_reconcile on merge_bot_tree_checks (repo, reconciled_at nulls first, id)
where reconcile_active and state not in ('binding', 'post_intended', 'post_sending');
