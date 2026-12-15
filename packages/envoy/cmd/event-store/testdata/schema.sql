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

CREATE TABLE IF NOT EXISTS events.writer_marks (
    stream LowCardinality(String),
    filters String,
    through UInt64,
    through_key String,
    created DateTime64(9, 'UTC'),
    seen UInt64,
    seen_key String,
    canaries Array(String),
    prev_canaries Array(String),
    writer String,
    at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (stream, through, through_key, writer, at)
TTL toDateTime(at) + INTERVAL 30 DAY;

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

CREATE TABLE IF NOT EXISTS events.dispatch_history_by_issue (
    source_table LowCardinality(String),
    source_id String,
    at DateTime64(3, 'UTC'),
    project LowCardinality(String),
    issue_key String,
    row String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (issue_key, source_table, source_id);

-- The store's rule for the issue a pull request belongs to, events.pull_request_issue, and what it
-- reads: theorem-labs/agent-infra#12344 at f3e3805b, transcript-store-infra/events_0002_timeline.sql,
-- each statement as that file holds it, its comments left there, and the view made with CREATE VIEW IF
-- NOT EXISTS where that file replaces it, which this schema user may not. The history acceptance holds the
-- copied credit rows to this view, which is slice 2's: this copy follows that file.
CREATE TABLE IF NOT EXISTS events.pull_request_links (
    repo String,
    number UInt64,
    at DateTime64(9, 'UTC'),
    issue_key String,
    source LowCardinality(String),
    event_at DateTime64(9, 'UTC'),
    PROJECTION by_issue (SELECT * ORDER BY issue_key, repo, number, at)
) ENGINE = ReplicatedMergeTree
ORDER BY (repo, number, at, issue_key, source, event_at);

CREATE TABLE IF NOT EXISTS events.code_repositories (
    version UInt32,
    project LowCardinality(String),
    repository String,
    former_names Array(String),
    start_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (version, project, repository);

INSERT INTO events.code_repositories (version, project, repository, former_names, start_at)
SELECT 1, project, repository, former_names, toDateTime64(start_at, 3, 'UTC')
FROM values('project String, repository String, former_names Array(String), start_at String',
    ('AENGENVS', 'theorem-labs/binary-equivalence-taiga', [], '2026-09-09 19:39:49.000'),
    ('INFRA', 'cybermonklabs/legion', ['sjawhar/legion'], '2026-09-09 19:39:49.000'),
    ('INFRA', 'theorem-labs/agent-infra', [], '2026-10-13 22:28:19.000'),
    ('LINUX', 'theorem-labs/machcsl-riscv', [], '2026-09-25 16:11:20.000'),
    ('OSSV', 'theorem-labs/oss-verify-proofs-internal', [], '2026-10-19 03:37:26.000'),
    ('VLX', 'theorem-labs/machcsl-riscv', [], '2026-09-25 16:11:20.000'),
    ('XV6SSH', 'theorem-labs/dropbear-xv6', [], '2026-10-21 23:58:24.000'),
    ('ZLIB', 'theorem-labs/zlib-proof-hdo', [], '2026-10-19 21:40:08.000'))
WHERE (SELECT count() FROM events.code_repositories WHERE version = 1) = 0;

CREATE VIEW IF NOT EXISTS events.pull_request_issue AS
WITH
    (SELECT max(version) FROM events.code_repositories) AS listed,
    (SELECT groupArray((lower(former), lower(repository)))
        FROM (
            SELECT repository, arrayJoin(former_names) AS former FROM events.code_repositories
            WHERE version = listed
        )) AS renames,
    (SELECT groupUniqArray((lower(repo), number, repo))
        FROM (SELECT repo, number FROM events.pull_request_links WHERE source = 'delivery')) AS delivered
SELECT repo, number, issue_key,
    multiIf(source = 'copy', 'pull_request_heads', source = 'delivery', 'delivery_pull_requests',
        source = 'dispatch', 'event', 'branch') AS decided_by
FROM (
    SELECT if(arrayExists(x -> x.1 = lower(links.repo), renames),
            arrayFirst(x -> x.1 = lower(links.repo), renames).2, lower(links.repo)) AS repo, number, issue_key, source,
        row_number() OVER (PARTITION BY repo, number
            ORDER BY (source != 'branch') DESC, at DESC,
                multiIf(source = 'copy', 0, source = 'delivery', 1, 2) ASC,
                event_at DESC,
                has(delivered, (repo, number, links.repo)) DESC, links.repo ASC, issue_key ASC) AS rank
    FROM events.pull_request_links AS links
    WHERE NOT (source IN ('copy', 'delivery') AND issue_key = '')
)
WHERE rank = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_links_mv
REFRESH EVERY 2 MINUTE APPEND TO events.pull_request_links
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repo, number, at, issue_key, source, event_at FROM (
    SELECT lower(JSONExtractString(item, 'payload', 'repo')) AS repo, JSONExtractUInt(item, 'payload', 'number') AS number,
        published_at AS at, JSONExtractString(item, 'payload', 'to') AS issue_key, 'dispatch' AS source,
        toDateTime64(0, 9, 'UTC') AS event_at
    FROM events.bus_items
    WHERE kind = 'issue.pull_request_attribution_changed' AND number > 0
    UNION ALL
    SELECT JSONExtractString(row, 'repo') AS repo, JSONExtractUInt(row, 'number') AS number,
        toDateTime64(at, 9, 'UTC') AS at, JSONExtractString(row, 'issue_key') AS issue_key,
        if(source_table = 'delivery_pull_requests', 'delivery', 'copy') AS source,
        if(source_table = 'pull_request_heads',
            ifNull(parseDateTime64BestEffortOrNull(JSONExtractString(row, 'event_at'), 9, 'UTC'), toDateTime64(0, 9, 'UTC')),
            toDateTime64(0, 9, 'UTC')) AS event_at
    FROM events.dispatch_history_by_issue
    WHERE source_table IN ('pull_request_heads', 'delivery_pull_requests')
    UNION ALL
    SELECT repo, number, min(at) AS at, issue_key, 'branch' AS source, toDateTime64(0, 9, 'UTC') AS event_at
    FROM (
        SELECT lower(JSONExtractString(item, 'repo')) AS repo, toUInt64OrZero(JSONExtractString(item, 'number')) AS number,
            published_at AS at, issue_key
        FROM events.bus_items
        WHERE kind = 'pr' AND issue_key != ''
    )
    WHERE number > 0
    GROUP BY repo, number, issue_key
)
WHERE (repo, number, at, issue_key, source, event_at) NOT IN
    (SELECT repo, number, at, issue_key, source, event_at FROM events.pull_request_links);
