WITH fromUnixTimestamp64Milli({to:Int64}) AS cutoff,
first_user AS (
    SELECT session_id, argMin(tuple(/* tq:typed */), tuple(ts, seq, host)).1 AS typed
    FROM transcripts.messages
    WHERE session_id IN {ids:Array(String)} AND kind = 'user' AND ts <= cutoff
    GROUP BY session_id
)
SELECT session_id AS id FROM first_user WHERE typed
LIMIT {limit:UInt32}
