WITH
    parseDateTime64BestEffort({from:String}, 3, 'UTC') AS lower,
    parseDateTime64BestEffort({to:String}, 3, 'UTC') AS upper,
    ties AS (/* TIMELINE_SESSION_TIES */),
    identities AS (SELECT DISTINCT host, id FROM ties),
    moments AS (
        SELECT host, id, started_at AS observed FROM ties WHERE started_at >= lower AND started_at < upper
        UNION ALL
        SELECT host, id, ended_at FROM ties WHERE ended_at >= lower AND ended_at < upper
        UNION ALL
        SELECT toString(host), session_id, arrayJoin([started_at, ended_at]) AS observed
        FROM transcripts.calls
        WHERE (toString(host), session_id) IN (SELECT host, id FROM identities)
            AND ((started_at >= lower AND started_at < upper) OR (ended_at >= lower AND ended_at < upper))
            AND observed >= lower AND observed < upper
        UNION ALL
        SELECT toString(host), session_id, ts
        FROM transcripts.messages
        WHERE (toString(host), session_id) IN (SELECT host, id FROM identities)
            AND ts >= lower AND ts < upper AND (kind = 'assistant' OR role = 'compaction')
        UNION ALL
        SELECT toString(host), session_id, ts
        FROM transcripts.usage
        WHERE (toString(host), session_id) IN (SELECT host, id FROM identities)
            AND ts >= lower AND ts < upper AND role = 'assistant'
    ),
    last AS (
        SELECT host, id, maxOrNull(observed) AS last_seen
        FROM moments GROUP BY host, id
    )
SELECT ties.issueKey AS issue, uniqExact(tuple(ties.host, ties.id)) AS sessions,
    toUnixTimestamp64Milli(maxOrNull(last.last_seen)) AS latestActivity
FROM ties LEFT JOIN last ON ties.host = last.host AND ties.id = last.id
GROUP BY ties.issueKey
ORDER BY sessions DESC, issue
LIMIT 2001
SETTINGS max_memory_usage = 1500000000
