WITH fromUnixTimestamp64Milli({to:Int64}) AS cutoff,
    fromUnixTimestamp64Milli({from:Int64}) AS lower,
    latest_key AS (
        SELECT session_id AS id,
            argMax(tuple(call_id, host), tuple(started_at, coalesce(raw_line, 0), call_id, host)) AS key
        FROM transcripts.calls
        WHERE session_id IN {ids:Array(String)} AND started_at <= cutoff
        GROUP BY session_id
    ), latest AS (
        SELECT session_id AS id, tuple(tool, command, intent, started_at, host) AS item
        FROM transcripts.calls
        WHERE session_id IN {ids:Array(String)} AND started_at <= cutoff
            AND (session_id, call_id, host) IN (SELECT id, key.1, key.2 FROM latest_key)
    ), matching AS (
        SELECT session_id, call_id, tool, command, started_at
        FROM transcripts.calls
        WHERE session_id IN {ids:Array(String)} AND started_at BETWEEN lower AND cutoff
    )
SELECT l.id AS id, coalesce(l.item.1, 'Tool call') AS tool, toString(l.item.5) AS host,
    toUnixTimestamp64Milli(assumeNotNull(l.item.4)) AS at,
    toUnixTimestamp64Milli(minIf(m.started_at, notEmpty(l.item.2))) AS firstAt,
    uniqExactIf(m.call_id, notEmpty(m.call_id) AND notEmpty(l.item.2)) AS count,
    multiIf(
        empty(coalesce(l.item.2, '')), NULL,
        JSONType(coalesce(l.item.2, '')) = 'Object',
            if(empty(JSONExtractKeys(coalesce(l.item.2, ''))), 'No arguments',
                concat(toString(length(JSONExtractKeys(coalesce(l.item.2, '')))), ' argument fields; values not shown')),
        trimBoth(coalesce(l.item.2, '')) = '[]', 'No arguments',
        'Stored command text; not shown here'
    ) AS argumentSummary,
    substringUTF8(l.item.3, 1, 240) AS intent
FROM matching AS m RIGHT JOIN latest AS l
    ON m.session_id = l.id AND m.tool = l.item.1 AND m.command = l.item.2
GROUP BY l.id, l.item
LIMIT {limit:UInt32}
