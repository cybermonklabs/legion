-- The deployment owns these code measurement tables and the job's grants. The repository list
-- and GitHub deliveries come from Legion's migrations, not this fixture.
CREATE TABLE IF NOT EXISTS events.code_lines (
    project LowCardinality(String),
    repository String,
    pull_request UInt64,
    merged_at DateTime64(3, 'UTC'),
    counted_at DateTime64(3, 'UTC'),
    lines_added UInt64,
    lines_survived UInt64
) ENGINE = ReplicatedReplacingMergeTree(counted_at)
ORDER BY (project, repository, pull_request);

ALTER TABLE events.code_lines
    ADD COLUMN IF NOT EXISTS merge_commit String,
    ADD COLUMN IF NOT EXISTS head_branch String,
    ADD COLUMN IF NOT EXISTS login String,
    ADD COLUMN IF NOT EXISTS issue_keys Array(String),
    ADD COLUMN IF NOT EXISTS trailer_keys Array(String),
    ADD COLUMN IF NOT EXISTS gone UInt8;

CREATE TABLE IF NOT EXISTS events.code_removals (
    repository String,
    pull_request UInt64,
    counted_at DateTime64(3, 'UTC'),
    remover UInt64,
    remover_merge_commit String,
    remover_merged_at DateTime64(3, 'UTC'),
    remover_head_branch String,
    remover_login String,
    remover_issue_keys Array(String),
    remover_trailer_keys Array(String),
    lines_removed UInt64
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, pull_request, counted_at, remover);

CREATE TABLE IF NOT EXISTS events.code_tips (
    repository String,
    read_at DateTime64(3, 'UTC'),
    tip String,
    start_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, read_at, tip);

CREATE TABLE IF NOT EXISTS events.code_commit_pulls (
    repository String,
    commit String,
    pull_request UInt64,
    head_branch String,
    login String,
    issue_keys Array(String),
    trailer_keys Array(String),
    read_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(read_at)
ORDER BY (repository, commit);

CREATE OR REPLACE VIEW events.code_repository_list
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, lower(repository) AS repository,
       arrayMap(n -> lower(n), former_names) AS former_names, start_at
FROM events.code_repositories FINAL
WHERE version = (SELECT max(version) FROM events.code_repositories);

CREATE OR REPLACE VIEW events.code_repository_names
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT repository, arrayJoin(arrayConcat([repository], former_names)) AS name
FROM events.code_repository_list;

CREATE OR REPLACE VIEW events.github_pull_messages
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, number,
       toBool(JSONExtractString(payload, 'merged') = 'true') AS merged,
       JSONExtractString(payload, 'merge_commit_sha') AS merge_commit_sha,
       JSONExtractString(payload, 'head_ref') AS head_ref,
       JSONExtractString(payload, 'author') AS author,
       JSONExtractString(payload, 'title') AS title,
       JSONExtractString(payload, 'body') AS body,
       toBool(JSONExtractString(payload, 'body_truncated') = 'true') AS body_truncated,
       received_at
FROM events.github_deliveries
WHERE kind = 'pr' AND repository IN (SELECT name FROM events.code_repository_names);

CREATE USER IF NOT EXISTS events_code_survival IDENTIFIED WITH sha256_password BY 'code-survival-test';
GRANT SELECT ON system.columns TO events_code_survival;
GRANT SELECT, INSERT ON events.code_lines TO events_code_survival;
GRANT INSERT ON events.code_removals TO events_code_survival;
GRANT SELECT, INSERT ON events.code_tips TO events_code_survival;
GRANT SELECT, INSERT ON events.code_commit_pulls TO events_code_survival;
GRANT SELECT ON events.code_repository_list TO events_code_survival;
GRANT SELECT ON events.github_pull_messages TO events_code_survival;
