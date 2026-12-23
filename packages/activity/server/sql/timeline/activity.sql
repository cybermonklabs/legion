WITH
    parseDateTime64BestEffort({from:String}, 3, 'UTC') AS lower,
    parseDateTime64BestEffort({to:String}, 3, 'UTC') AS upper,
    activity AS (
        SELECT session_id, toString(host) AS host,
            toFloat64(toUnixTimestamp64Milli(assumeNotNull(started_at))) AS startMs,
            toFloat64(toUnixTimestamp64Milli(assumeNotNull(coalesce(ended_at, started_at)))) AS endMs,
            if(tool IN ('wait', 'AskUserQuestion'), 'waiting', 'tool') AS phase
        FROM transcripts.calls
        WHERE session_id IN {ids:Array(String)} AND concat(toString(host), '/', session_id) IN {sessions:Array(String)}
            AND started_at < upper AND coalesce(ended_at, started_at) >= lower
        UNION ALL
        SELECT session_id, toString(host) AS host,
            toFloat64(toUnixTimestamp64Milli(assumeNotNull(ts))) AS startMs,
            startMs AS endMs,
            if(role = 'compaction', 'compaction', 'model') AS phase
        FROM transcripts.messages
        WHERE session_id IN {ids:Array(String)} AND concat(toString(host), '/', session_id) IN {sessions:Array(String)}
            AND ts >= lower AND ts < upper AND (kind = 'assistant' OR role = 'compaction')
        UNION ALL
        SELECT session_id, toString(host) AS host,
            toFloat64(toUnixTimestamp64Milli(assumeNotNull(ts))) AS startMs,
            startMs AS endMs, 'model' AS phase
        FROM transcripts.usage
        WHERE session_id IN {ids:Array(String)} AND concat(toString(host), '/', session_id) IN {sessions:Array(String)}
            AND ts >= lower AND ts < upper AND role = 'assistant'
    )
SELECT session_id AS id, host, groupUniqArray(tuple(startMs, endMs, phase)) AS activity
FROM activity GROUP BY session_id, host
LIMIT 2001
