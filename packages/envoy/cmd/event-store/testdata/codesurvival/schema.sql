-- The code-survival job's tables and its ClickHouse user, as the deployment's schema file makes them,
-- for TestCodeSurvivalLive. events.bus and events.gaps come from testdata/schema.sql, run first.
CREATE TABLE IF NOT EXISTS events.code_repositories (version UInt32, project LowCardinality(String), repository String, former_names Array(String), start_at DateTime64(3, 'UTC')) ENGINE = ReplicatedReplacingMergeTree ORDER BY (version, project, repository);
CREATE TABLE IF NOT EXISTS events.code_groups (version UInt32, project LowCardinality(String), position UInt16, name String, branch_prefixes Array(String), logins Array(String)) ENGINE = ReplicatedReplacingMergeTree ORDER BY (version, project, position);
-- events.code_lines keeps the shape it was first made with and gains the job's columns.
CREATE TABLE IF NOT EXISTS events.code_lines (project LowCardinality(String), repository String, pull_request UInt64, merged_at DateTime64(3, 'UTC'), counted_at DateTime64(3, 'UTC'), lines_added UInt64, lines_survived UInt64) ENGINE = ReplicatedReplacingMergeTree(counted_at) ORDER BY (project, repository, pull_request);
ALTER TABLE events.code_lines ADD COLUMN IF NOT EXISTS merge_commit String, ADD COLUMN IF NOT EXISTS head_branch String, ADD COLUMN IF NOT EXISTS login String, ADD COLUMN IF NOT EXISTS issue_keys Array(String), ADD COLUMN IF NOT EXISTS trailer_keys Array(String), ADD COLUMN IF NOT EXISTS gone UInt8;
CREATE TABLE IF NOT EXISTS events.code_removals (repository String, pull_request UInt64, counted_at DateTime64(3, 'UTC'), remover UInt64, remover_merge_commit String, remover_merged_at DateTime64(3, 'UTC'), remover_head_branch String, remover_login String, remover_issue_keys Array(String), remover_trailer_keys Array(String), lines_removed UInt64) ENGINE = ReplicatedReplacingMergeTree ORDER BY (repository, pull_request, counted_at, remover);
CREATE TABLE IF NOT EXISTS events.code_tips (repository String, read_at DateTime64(3, 'UTC'), tip String) ENGINE = ReplicatedReplacingMergeTree ORDER BY (repository, read_at, tip);
CREATE TABLE IF NOT EXISTS events.code_commit_pulls (repository String, commit String, pull_request UInt64, head_branch String, login String, issue_keys Array(String), trailer_keys Array(String), read_at DateTime64(3, 'UTC')) ENGINE = ReplicatedReplacingMergeTree(read_at) ORDER BY (repository, commit);
CREATE USER IF NOT EXISTS events_code_survival IDENTIFIED BY 'code-survival';
GRANT SELECT ON events.bus TO events_code_survival;
GRANT SELECT ON events.gaps TO events_code_survival;
GRANT SELECT ON events.code_repositories TO events_code_survival;
GRANT SELECT ON events.code_lines TO events_code_survival;
GRANT SELECT ON events.code_tips TO events_code_survival;
GRANT INSERT ON events.code_lines TO events_code_survival;
GRANT INSERT ON events.code_removals TO events_code_survival;
GRANT INSERT ON events.code_tips TO events_code_survival;
GRANT SELECT, INSERT ON events.code_commit_pulls TO events_code_survival;
