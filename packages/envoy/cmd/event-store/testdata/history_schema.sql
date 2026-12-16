-- What the history acceptance loads after the store's own schema file (events_0001_bus.sql): the
-- history table the copy writes, ordered by issue, and the store's rule for the issue a pull
-- request belongs to.
CREATE TABLE IF NOT EXISTS events.dispatch_history_by_issue (
    source_table LowCardinality(String),
    source_id String,
    at DateTime64(3, 'UTC'),
    project LowCardinality(String),
    issue_key String,
    row String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (issue_key, source_table, source_id);

-- Copied from the deployment repository's transcript-store-infra/events_0002_timeline.sql at commit
-- f3e3805b46c17424ad973612dc9026bf1d3bda2e: the store's rule for the issue a pull request belongs
-- to, the view events.pull_request_issue, and what it reads. Each statement is as that file holds
-- it, without its comments, but two: the view is made with CREATE VIEW IF NOT EXISTS where that
-- file replaces it, which this schema user may not, and the file's list of the deployment's
-- repositories and their former names (events.code_repositories, version 1) is left out, since it
-- names the deployment's repositories, and the view reads an empty list as no former name. When
-- that file changes, this copy changes with it.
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
