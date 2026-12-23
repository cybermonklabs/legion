WITH fromUnixTimestamp64Milli({to:Int64}) AS cutoff,
activity AS (
    SELECT session_id, host,
        if(ended_at <= cutoff, ended_at, started_at) AS ts,
        coalesce(nullIf(tool, ''), 'Tool call') AS label
    FROM transcripts.tool_calls
    WHERE session_id IN {ids:Array(String)} AND started_at <= cutoff
    UNION ALL
    SELECT session_id, host, ts, if(role = 'compaction', 'Compaction', 'Model response') AS label
    FROM transcripts.messages
    WHERE session_id IN {ids:Array(String)} AND ts <= cutoff
        AND (kind = 'assistant' OR role = 'compaction')
    UNION ALL
    SELECT session_id, host, ts, 'Model response' AS label
    FROM transcripts.usage
    WHERE session_id IN {ids:Array(String)} AND ts <= cutoff AND role = 'assistant'
)
SELECT session_id AS id, toUnixTimestamp64Milli(assumeNotNull(max(ts))) AS at,
    argMax(a.label, tuple(ts, a.label, host)) AS label,
    toString(argMax(host, tuple(ts, a.label, host))) AS sourceHost
FROM activity AS a WHERE ts IS NOT NULL
GROUP BY session_id
LIMIT {limit:UInt32}
