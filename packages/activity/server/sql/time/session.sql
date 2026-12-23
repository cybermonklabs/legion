,
    clipped AS (
        SELECT m.host AS host, m.session_id AS session_id, m.worker_role AS role,
            toUnixTimestamp64Milli(greatest(i.started_at, lower)) AS first_ms,
            toUnixTimestamp64Milli(least(i.ended_at, upper)) AS last_ms,
            toInt32(i.state IN ('model', 'tool_work', 'stalled', 'interrupted')) AS work_delta
        FROM events.session_intervals AS i
        INNER JOIN members AS m ON m.host = i.host AND m.session_id = i.session_id
        WHERE i.host IN {hosts:Array(String)} AND i.clock = 'whole'
            AND i.state IN ('model', 'tool_work', 'stalled', 'interrupted', 'poll_loop', 'message_wait', 'parked')
            AND i.started_at < upper AND i.ended_at > lower AND i.ended_at > i.started_at
    ),
    swept AS (
        SELECT host, session_id, role,
            arraySort(arrayFlatten(groupArray([(first_ms, work_delta, toInt32(1)), (last_ms, -work_delta, toInt32(-1))]))) AS edges,
            arrayMap(x -> x.1, edges) AS times,
            arrayCumSum(arrayMap(x -> x.2, edges)) AS working,
            arrayCumSum(arrayMap(x -> x.3, edges)) AS classed,
            arrayMap((first, last) -> last - first, times, arrayPushBack(arrayPopFront(times), times[-1])) AS elapsed
        FROM clipped GROUP BY host, session_id, role
    )
SELECT host, session_id AS sessionId, role,
    arraySum(arrayMap((w, d) -> if(w > 0, d, 0), working, elapsed)) / 1000 AS workingSeconds,
    arraySum(arrayMap((w, c, d) -> if(w = 0 AND c > 0, d, 0), working, classed, elapsed)) / 1000 AS waitingSeconds
FROM swept
ORDER BY (workingSeconds + waitingSeconds) DESC, host, sessionId
LIMIT 20001
SETTINGS max_memory_usage = 1500000000
