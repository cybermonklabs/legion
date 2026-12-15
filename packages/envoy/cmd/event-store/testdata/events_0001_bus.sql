-- transcript-store-infra/events_0001_bus.sql of theorem-labs/agent-infra#12381 (branch
-- INFRA-979-coverage-schema at 07aac0476f3c, blob 6490e5c5bd59, last changed in b0e9a0626df1),
-- copied as it stands: the store's own schema, which the live stack loads before schema.sql.
CREATE TABLE IF NOT EXISTS events.bus (
    stream LowCardinality(String),
    stream_seq UInt64,
    subject String,
    published_at DateTime64(9, 'UTC'),
    written_at DateTime64(3, 'UTC'),
    raw String,
    message_key String MATERIALIZED lower(hex(SHA256(concat(subject, '\n', toString(toUnixTimestamp64Nano(published_at)), '\n', raw))))
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (stream, message_key);

CREATE TABLE IF NOT EXISTS events.gaps (
    stream LowCardinality(String),
    first_seq UInt64,
    last_seq UInt64,
    found_at DateTime64(3, 'UTC'),
    reason String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (stream, first_seq, last_seq, reason);

CREATE TABLE IF NOT EXISTS events.writer_coverage (
    stream LowCardinality(String),
    replica LowCardinality(String),
    covered_through UInt64,
    last_seen UInt64,
    last_seen_published_at DateTime64(9, 'UTC'),
    at DateTime64(3, 'UTC'),
    bus_block UInt64,
    gaps_block UInt64
) ENGINE = ReplicatedReplacingMergeTree(at)
ORDER BY (stream, replica);

-- A store that applied an older form of this file holds writer_checkpoint, which nothing reads;
-- ts_schema may drop that table alone (clickhouse.go's comment at ts_schema).
DROP TABLE IF EXISTS events.writer_checkpoint;

CREATE TABLE IF NOT EXISTS events.bus_items (
    project LowCardinality(String),
    issue_key String,
    kind LowCardinality(String),
    published_at DateTime64(9, 'UTC'),
    stream LowCardinality(String),
    message_key String,
    stream_seq UInt64,
    item_index UInt32,
    item String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, published_at, stream, message_key, item_index);

CREATE MATERIALIZED VIEW IF NOT EXISTS events.bus_items_mv TO events.bus_items AS WITH
    JSONExtractString(raw, 'payload') AS payload,
    startsWith(subject, 'notifications.legion.') AS is_legion,
    startsWith(subject, 'notifications.dispatch.') AS is_dispatch,
    startsWith(subject, 'notifications.github.') AS is_github,
    JSONExtractArrayRaw(payload, 'events') AS state_events,
    if(is_legion AND notEmpty(state_events), state_events, [payload]) AS items,
    arrayJoin(arrayZip(arrayEnumerate(items), items)) AS event,
    JSONExtractString(payload, 'kind') AS github_kind,
    multiIf(github_kind = 'pr', JSONExtractString(payload, 'head_ref'),
            github_kind = 'push', replaceRegexpOne(JSONExtractString(payload, 'ref'), '^refs/heads/', ''),
            github_kind = 'workflow', JSONExtractString(payload, 'head_branch'), '') AS branch,
    multiIf(is_legion, JSONExtractString(event.2, 'issue'),
            is_dispatch, JSONExtractString(payload, 'issue_key'),
            is_github, extract(branch, '^legion/([A-Z][A-Z0-9]*-[0-9]+)$'), '') AS issue_key
SELECT
    if(is_legion OR is_dispatch, JSONExtractString(payload, 'project'), if(notEmpty(issue_key), splitByChar('-', issue_key)[1], '')) AS project,
    issue_key,
    multiIf(is_legion, JSONExtractString(event.2, 'kind'),
            is_dispatch, JSONExtractString(payload, 'type'),
            is_github, github_kind, '') AS kind,
    published_at, stream, message_key, stream_seq,
    toUInt32(event.1 - 1) AS item_index,
    event.2 AS item
FROM events.bus;

CREATE TABLE IF NOT EXISTS events.dispatch_history (
    source_table LowCardinality(String),
    source_id String,
    at DateTime64(3, 'UTC'),
    project LowCardinality(String),
    issue_key String,
    row String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (source_table, source_id);

CREATE TABLE IF NOT EXISTS events.alert_rules (
    name String,
    query String,
    schedule String,
    route String DEFAULT 'tree-architect'
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY name;

CREATE TABLE IF NOT EXISTS events.alert_state (
    rule String,
    item_key String,
    first_at DateTime64(3, 'UTC'),
    last_at DateTime64(3, 'UTC'),
    sent UInt8,
    answer String
) ENGINE = ReplicatedReplacingMergeTree(last_at)
ORDER BY (rule, item_key);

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
