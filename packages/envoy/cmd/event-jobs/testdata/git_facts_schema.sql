-- The deployment owns these Git facts and merge proof tables, their views and grants.
-- The standalone fixture lets container tests read the same row shapes as their readers.
-- testdata/schema.sql is loaded first: github_pull_items reads its repository names.

CREATE TABLE IF NOT EXISTS events.git_base_commits (
    repo String,
    sha String,
    committed_at DateTime64(3, 'UTC'),
    pr UInt64,
    files Array(String),
    run_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repo, sha);

CREATE TABLE IF NOT EXISTS events.git_merge_proofs (
    repo String,
    sha String,
    first_parent String,
    repository_id Nullable(UInt64),
    pr_state LowCardinality(String),
    pr Nullable(UInt64),
    merged_at Nullable(DateTime64(3, 'UTC')),
    evidence LowCardinality(String),
    files Array(Tuple(
        old_path String,
        new_path String,
        status LowCardinality(String),
        before_count Nullable(UInt32),
        after_count Nullable(UInt32),
        complete UInt8,
        declarations Array(Tuple(
            side LowCardinality(String),
            kind LowCardinality(String),
            name Nullable(String),
            count UInt32)),
        reason LowCardinality(String))),
    run_at DateTime64(3, 'UTC'),
    CONSTRAINT git_merge_proofs_v5_evidence CHECK evidence IN ('declarations_complete', 'declarations_incomplete', 'no_lean_or_rocq_file')
) ENGINE = ReplicatedReplacingMergeTree(run_at)
ORDER BY (repo, sha);

CREATE TABLE IF NOT EXISTS events.git_merges (
    repo String,
    pr UInt64,
    sha String,
    run_at DateTime64(3, 'UTC'),
    head_sha String,
    committed_at DateTime64(3, 'UTC'),
    second_parent String,
    second_parent_on_base UInt8,
    conflicted UInt8,
    conflict_files Array(String)
) ENGINE = ReplicatedReplacingMergeTree(run_at)
ORDER BY (repo, pr, sha);

CREATE TABLE IF NOT EXISTS events.git_conflicts (
    run_at DateTime64(3, 'UTC'),
    repo String,
    pr UInt64,
    head_sha String,
    base_tip String,
    conflicted UInt8,
    files Array(String),
    onset_sha String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repo, pr, run_at);

CREATE TABLE IF NOT EXISTS events.git_pair_conflicts (
    repo String,
    root String,
    run_at DateTime64(3, 'UTC'),
    pr_a UInt64,
    pr_b UInt64,
    conflicted UInt8,
    files Array(String),
    open_prs UInt32
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repo, root, run_at, pr_a, pr_b);

CREATE TABLE IF NOT EXISTS events.git_return_fixes (
    repo String,
    pr UInt64,
    review_id UInt64,
    reviewer String,
    reviewed_at DateTime64(3, 'UTC'),
    review_sha String,
    next_sha String,
    documents UInt32,
    comments UInt32,
    tests UInt32,
    production UInt32,
    run_at DateTime64(3, 'UTC'),
    line_count_kind LowCardinality(String) DEFAULT 'upper_bound'
) ENGINE = ReplicatedReplacingMergeTree(run_at)
ORDER BY (repo, pr, review_id);

CREATE TABLE IF NOT EXISTS events.git_approvals (
    repo String,
    pr UInt64,
    review_id UInt64,
    reviewer String,
    approved_at DateTime64(3, 'UTC'),
    approved_head String,
    dismissed UInt8
) ENGINE = ReplicatedReplacingMergeTree(dismissed)
ORDER BY (repo, pr, review_id);

CREATE TABLE IF NOT EXISTS events.git_pr_runs (
    repo String,
    pr UInt64,
    run_at DateTime64(3, 'UTC'),
    head_sha String,
    state LowCardinality(String),
    state_at DateTime64(3, 'UTC') DEFAULT run_at
) ENGINE = ReplicatedReplacingMergeTree(run_at)
ORDER BY (repo, pr);

CREATE TABLE IF NOT EXISTS events.git_runs (
    repo String,
    run_at DateTime64(3, 'UTC'),
    tip String,
    ok UInt8,
    error String,
    backfill_from DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repo, run_at);

CREATE TABLE IF NOT EXISTS events.review_apps (
    version UInt32,
    repo String,
    login String,
    kind LowCardinality(String)
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (version, repo, login);

CREATE OR REPLACE VIEW events.review_app_list
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repo, login, kind
FROM events.review_apps FINAL
WHERE version = (SELECT max(version) FROM events.review_apps);

CREATE OR REPLACE VIEW events.github_pull_items
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (SELECT groupArray((name, repository)) FROM events.code_repository_names) AS names
SELECT listed AS repository, fact_key, number, kind, action,
       lower(JSONExtractString(payload, 'state')) AS state,
       toBool(JSONExtractString(payload, 'merged') = 'true') AS merged,
       JSONExtractString(payload, 'head_sha') AS head_sha,
       JSONExtractString(payload, 'head_ref') AS head_ref,
       JSONExtractString(payload, 'base_ref') AS base_ref,
       JSONExtractString(payload, 'merge_commit_sha') AS merge_commit_sha,
       if(kind = 'review', toUInt64OrZero(JSONExtractString(payload, 'review_id')), toUInt64(0)) AS review_id,
       if(kind = 'review', lower(JSONExtractString(payload, 'state')), '') AS review_state,
       JSONExtractString(payload, 'commit_id') AS commit_id,
       JSONExtractString(payload, 'author') AS author,
       parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'submitted_at'), 3, 'UTC') AS submitted_at,
       received_at,
       repository_id,
       parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC') AS merged_at
FROM (
    SELECT arrayFirst(n -> n.1 = repository, names).2 AS listed, fact_key, number, kind, action, payload, received_at, repository_id
    FROM events.github_deliveries
    WHERE kind IN ('pr', 'review') AND number > 0
        AND repository IN (SELECT name FROM events.code_repository_names)
)
WHERE listed != '';

CREATE OR REPLACE VIEW events.git_merges_current AS
SELECT repo, pr, m.1 AS sha, m.2 AS run_at, m.3 AS head_sha, m.4 AS committed_at, m.5 AS second_parent,
       m.6 AS second_parent_on_base, m.7 AS conflicted, m.8 AS conflict_files
FROM (
    SELECT repo, pr,
           groupArrayIf(merge, side = 'm') AS merges,
           maxIf(run_at, side = 'r') AS last_run
    FROM (
        SELECT repo, pr, 'm' AS side, run_at,
               (sha, run_at, head_sha, committed_at, second_parent, second_parent_on_base, conflicted, conflict_files) AS merge
        FROM events.git_merges FINAL
        UNION ALL
        SELECT repo, pr, 'r', run_at,
               ('', run_at, '', toDateTime64(0, 3, 'UTC'), '', toUInt8(0), toUInt8(0), CAST([], 'Array(String)'))
        FROM events.git_pr_runs FINAL
    )
    GROUP BY repo, pr
)
ARRAY JOIN merges AS m
WHERE m.2 >= last_run;

CREATE USER IF NOT EXISTS events_git IDENTIFIED WITH sha256_password BY 'git-facts-test';
GRANT SELECT ON system.columns TO events_git;
GRANT SELECT ON system.replicas TO events_git;
GRANT SELECT ON events.code_repository_list TO events_git;
GRANT SELECT ON events.github_pull_items TO events_git;
GRANT SELECT ON events.review_app_list TO events_git;
GRANT INSERT ON events.git_base_commits TO events_git;
GRANT SELECT ON events.git_merge_proofs TO events_git;
GRANT SELECT, INSERT ON events.git_merges TO events_git;
GRANT INSERT ON events.git_pair_conflicts TO events_git;
GRANT SELECT, INSERT ON events.git_pr_runs TO events_git;
GRANT SELECT, INSERT ON events.git_runs TO events_git;
GRANT SELECT, INSERT ON events.git_conflicts TO events_git;
GRANT SELECT, INSERT ON events.git_return_fixes TO events_git;
GRANT SELECT, INSERT ON events.git_approvals TO events_git;

CREATE USER IF NOT EXISTS events_merge_proofs IDENTIFIED WITH sha256_password BY 'merge-proofs-test';
GRANT SELECT ON system.columns TO events_merge_proofs;
GRANT SELECT ON events.code_repository_list TO events_merge_proofs;
GRANT SELECT ON events.github_pull_items TO events_merge_proofs;
GRANT SELECT ON events.git_runs TO events_merge_proofs;
GRANT SELECT, INSERT ON events.git_merge_proofs TO events_merge_proofs;
