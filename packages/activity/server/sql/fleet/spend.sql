WITH responses AS (
    SELECT session_id,
        argMax(cost_usd, tuple(batch, raw_line, host)) AS cost
    FROM transcripts.usage
    WHERE session_id IN {ids:Array(String)} AND role = 'assistant'
        AND ts >= fromUnixTimestamp64Milli({from:Int64}) AND ts <= fromUnixTimestamp64Milli({to:Int64})
    GROUP BY session_id,
        if(notEmpty(response_id) AND response_id_kind != 'synthetic', assumeNotNull(response_id), ''),
        if(notEmpty(response_id) AND response_id_kind != 'synthetic', 0, toUnixTimestamp64Milli(assumeNotNull(ts))),
        if(notEmpty(response_id) AND response_id_kind != 'synthetic', 0, seq)
)
SELECT session_id AS id, sum(coalesce(cost, 0)) AS usd, countIf(cost IS NOT NULL) AS priced,
    countIf(cost IS NULL) AS unpriced
FROM responses GROUP BY session_id
LIMIT {limit:UInt32}
