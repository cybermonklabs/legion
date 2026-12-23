WITH
    fromUnixTimestamp64Milli({toMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli(nullIf({fromMs:Int64}, 0), 'UTC') AS override_start,
    scoped AS (
        SELECT type, issue_key, issued_at, event_id, actor_id, payload
        FROM events.dispatch_events_public
        WHERE issue_key IN {keys:Array(String)} AND issued_at <= cutoff
    ),
    comments AS (
        SELECT issue_key, JSONExtractString(payload, 'id') AS id,
            argMax(tuple(type, issued_at, JSONExtractString(payload, 'body')), tuple(issued_at, event_id)) AS latest,
            argMaxIf(tuple(actor_id, issued_at), event_id, type = 'comment.created') AS original
        FROM scoped
        WHERE type IN ('comment.created', 'comment.edited', 'comment.deleted')
        GROUP BY issue_key, id
    ),
    checkpoint AS (
        SELECT issue_key, id, original.2 AS seen_at
        FROM comments WHERE original.1 = {operator:String} AND latest.1 != 'comment.deleted'
        ORDER BY seen_at DESC, id DESC LIMIT 1
    ),
    asks AS (
        SELECT issue_key, JSONExtractString(payload, 'id') AS id,
            argMax(tuple(JSONExtractString(payload, 'state'), JSONExtractString(payload, 'question')), tuple(issued_at, event_id)) AS latest,
            minOrNullIf(issued_at, type = 'ask.opened') AS asked_at
        FROM scoped
        WHERE type IN ('ask.opened', 'ask.edited', 'ask.answered', 'ask.resolved', 'ask.reopened')
            AND JSONExtractString(payload, 'state') != ''
        GROUP BY issue_key, id
    ),
    states AS (
        SELECT issue_key, status_at, status_to
        FROM events.issue_lives_public
        WHERE issue_key IN {keys:Array(String)}
    )
SELECT * FROM (
    SELECT 'checkpoint' AS kind, issue_key, id, toUnixTimestamp64Milli(seen_at) AS at, '' AS label, '' AS previous
    FROM checkpoint
    UNION ALL
    SELECT * FROM (
        SELECT 'comment' AS kind, issue_key, id, toUnixTimestamp64Milli(latest.2) AS at, latest.3 AS label, '' AS previous
        FROM comments
        WHERE latest.1 != 'comment.deleted' AND original.1 != ''
            AND match(latest.3, '(?i)^\\s*(?:[#>*_]+\\s*)*status(?:\\s+(?:at|as of)\\b|\\s+update\\b|\\s*[:—–-])')
        ORDER BY at DESC, id DESC LIMIT 1 BY issue_key
    )
    UNION ALL
    SELECT 'ask' AS kind, issue_key, id, toUnixTimestamp64Milli(assumeNotNull(asked_at)) AS at, latest.2 AS label, '' AS previous
    FROM asks WHERE latest.1 = 'open' AND asked_at IS NOT NULL
    UNION ALL
    SELECT 'state' AS kind, issue_key, '' AS id, toUnixTimestamp64Milli(status_at[i]) AS at, status_to[i] AS label, status_to[i - 1] AS previous
    FROM states ARRAY JOIN arrayEnumerate(status_at) AS i
    WHERE i > 1 AND status_to[i] != status_to[i - 1] AND status_at[i] <= cutoff
        AND status_at[i] > coalesce(override_start, (SELECT toNullable(seen_at) FROM checkpoint))
    UNION ALL
    SELECT 'filed' AS kind, issue_key, '', toUnixTimestamp64Milli(min(issued_at)) AS at,
        argMin(JSONExtractString(payload, 'title'), tuple(issued_at, event_id)) AS label,
        argMin(JSONExtractString(payload, 'status'), tuple(issued_at, event_id)) AS previous
    FROM scoped WHERE type = 'issue.created'
        AND issued_at > coalesce(override_start, (SELECT toNullable(seen_at) FROM checkpoint))
    GROUP BY issue_key
)
ORDER BY at DESC, issue_key, kind, id
LIMIT 2001
SETTINGS max_memory_usage = 1500000000
