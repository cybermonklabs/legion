WITH
    parseDateTime64BestEffort({from:String}, 3, 'UTC') AS lower,
    parseDateTime64BestEffort({to:String}, 3, 'UTC') AS upper,
    mentions AS (
        SELECT session_id AS id, toString(host) AS host,
            arrayJoin(arrayIntersect(extractAll(upperUTF8(text), '[A-Z][A-Z0-9]*-[0-9]+'), {keys:Array(String)})) AS issueKey,
            min(ts) AS firstMention
        FROM transcripts.messages
        WHERE ts >= lower AND ts < upper AND kind IN ('user', 'assistant') AND text != ''
        GROUP BY id, host, issueKey
    )
SELECT mentions.id, mentions.host, issueKey,
    coalesce(nullIf(title, ''), nullIf(role, ''), 'Agent session') AS label,
    toFloat64(toUnixTimestamp64Milli(assumeNotNull(firstMention))) AS at
FROM mentions LEFT JOIN transcripts.sessions_latest AS s
    ON (mentions.id, mentions.host) = (s.session_id, toString(s.host))
WHERE concat(mentions.host, '/', mentions.id, '/', issueKey) NOT IN {confirmed:Array(String)}
ORDER BY at DESC, mentions.id, issueKey
LIMIT 101 OFFSET {offset:UInt32}
