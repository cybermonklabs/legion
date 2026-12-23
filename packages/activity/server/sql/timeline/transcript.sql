WITH
    parseDateTime64BestEffort({from:String}, 3, 'UTC') AS lower,
    parseDateTime64BestEffort({to:String}, 3, 'UTC') AS upper,
    entries AS (
        SELECT concat('message-', toString(seq)) AS id, assumeNotNull(ts) AS at,
            if(role = 'compaction', 'compaction', toString(kind)) AS kind,
            substringUTF8(text, 1, 3500) AS text, raw_line AS line
        FROM transcripts.messages
        WHERE host = {host:String} AND session_id = {session:String} AND ts >= lower AND ts < upper
          AND (kind IN ('assistant', 'user', 'system', 'error') OR role = 'compaction') AND text != ''
        UNION ALL
        SELECT concat('tool-', call_id), assumeNotNull(started_at),
            coalesce(tool, 'Tool call'), substringUTF8(coalesce(nullIf(intent, ''), command, ''), 1, 3500),
            coalesce(raw_line, 0)
        FROM transcripts.calls
        WHERE host = {host:String} AND session_id = {session:String} AND started_at >= lower AND started_at < upper
    )
SELECT id, toFloat64(toUnixTimestamp64Milli(at)) AS at, kind, text
FROM entries ORDER BY at, line, id
LIMIT 101 OFFSET {offset:UInt32}
